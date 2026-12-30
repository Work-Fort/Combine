package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

const (
	// maxTransferBundle is the limit of the contract, and maxTransferAnswer that for JSON here.
	maxTransferBundle = 32 << 20
	maxTransferAnswer = 1 << 20
	// transferTimeout leaves time for the upload and for the checks of the target.
	transferTimeout = 5 * time.Minute
)

// NewTransferCmd creates the command that moves exact revisions between Forts.
func NewTransferCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "transfer",
		Short: "Move exact revisions between Forts",
	}
	cmd.AddCommand(newTransferPullCmd())
	return cmd
}

type transferPull struct {
	cliOptions
	source                            apiclient.Config
	repo, sourceFort, baseBranch, key string
}

func newTransferPullCmd() *cobra.Command {
	p := &transferPull{}
	cmd := &cobra.Command{
		Use:   "pull OFFER_ID",
		Short: "Fetch an offered revision from another Fort and import it into quarantine",
		Long: "Fetch the bundle of an offer from the Combine of another Fort, and upload it to this one, which checks it with the source and keeps it in quarantine. " +
			"The source gets only the --source-* credential and the target only the other one. No COMBINE_* variable is ever used for the source.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error { return p.run(c.Context(), c.OutOrStdout(), args[0]) },
	}
	p.bindPersistentFlags(cmd)
	f := cmd.Flags()
	f.StringVar(&p.repo, "repo", "", "Repository to import into")
	f.StringVar(&p.baseBranch, "base-branch", "main", "Approved branch of the repository that contains the base commit")
	f.StringVar(&p.sourceFort, "source-fort", "", "ID of the Fort that made the offer, as configured at the target")
	f.StringVar(&p.key, "idempotency-key", "", "Key that makes a repeated import the same one (default random)")
	f.StringVar(&p.source.ServerURL, "source-url", "", "Combine base URL of the source")
	f.StringVar(&p.source.CredentialsFile, "source-credentials-file", "", "Path to a credentials file for the source")
	f.StringVar(&p.source.TokenFile, "source-token-file", "", "Path to a file with a Bearer token for the source")
	f.StringVar(&p.source.ClientCert, "source-client-cert", "", "Client TLS certificate PEM path for the source")
	f.StringVar(&p.source.ClientKey, "source-client-key", "", "Client TLS private key PEM path for the source")
	f.StringVar(&p.source.CACert, "source-ca-cert", "", "CA certificate PEM bundle path for the source")
	for _, name := range []string{"repo", "source-fort", "source-url"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}

func (p *transferPull) run(ctx context.Context, out io.Writer, offerID string) error {
	if p.key == "" {
		p.key = "pull-" + rand.Text()
	}
	p.source.NoEnv = true
	for _, c := range []*apiclient.Config{&p.source, &p.clientCfg} {
		c.NoRedirects, c.Timeout = true, transferTimeout
	}
	source, err := apiclient.New(p.source)
	if err != nil {
		return fmt.Errorf("source: %w", err)
	}
	target, err := p.client()
	if err != nil {
		return fmt.Errorf("target: %w", err)
	}

	path := "/api/v1/revision-offers/" + url.PathEscape(offerID)
	raw, err := transferAnswer(source.Send(ctx, http.MethodGet, path, "", nil, 0))
	if err != nil {
		return fmt.Errorf("read offer: %w", err)
	}
	var offer combinev1.RevisionOffer
	if err := wire.Unmarshal(raw, &offer); err != nil {
		return fmt.Errorf("decode offer: %w", err)
	}
	switch {
	case offer.GetOfferId() != offerID:
		return errors.New("the source answered with another offer")
	case offer.GetSourceFortId() != p.sourceFort:
		return fmt.Errorf("the offer is from Fort %q, not %q", offer.GetSourceFortId(), p.sourceFort)
	case offer.GetStatus() != combinev1.RevisionOfferStatus_REVISION_OFFER_STATUS_ACTIVE:
		return errors.New("the offer was revoked or has expired")
	case offer.GetBundleSizeBytes() <= 0 || offer.GetBundleSizeBytes() > maxTransferBundle:
		return fmt.Errorf("the bundle has %d bytes, more than allowed", offer.GetBundleSizeBytes())
	}

	file, err := os.CreateTemp("", "combine-transfer-*.bundle")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name()) //nolint:errcheck
	defer file.Close()           //nolint:errcheck
	if err := fetchBundle(ctx, source, path+"/bundle", &offer, file); err != nil {
		return fmt.Errorf("fetch bundle: %w", err)
	}
	if raw, err = p.upload(ctx, target, &offer, file); err != nil {
		return fmt.Errorf("import: %w", err)
	}
	if p.jsonOut {
		return writeJSONBytes(out, raw)
	}
	var receipt combinev1.RevisionImportReceipt
	if err := wire.Unmarshal(raw, &receipt); err != nil {
		return fmt.Errorf("decode receipt: %w", err)
	}
	_, err = fmt.Fprintf(out, "Imported %s as %s (%d commits, head %s).\n", receipt.GetOfferId(), receipt.GetImportId(), len(receipt.GetCommitShas()), receipt.GetHeadSha())
	return err
}

// fetchBundle writes the bundle of an offer to file and checks that it is the one offered.
func fetchBundle(ctx context.Context, source *apiclient.Client, path string, offer *combinev1.RevisionOffer, file io.Writer) error {
	resp, err := source.Send(ctx, http.MethodGet, path, "", nil, 0)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		return transferRefused(resp)
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, sum), io.LimitReader(resp.Body, offer.GetBundleSizeBytes()+1))
	if err != nil {
		return err
	}
	if n != offer.GetBundleSizeBytes() || hex.EncodeToString(sum.Sum(nil)) != offer.GetBundleSha256() {
		return errors.New("the bytes are not those of the offer")
	}
	return nil
}

func (p *transferPull) upload(ctx context.Context, target *apiclient.Client, offer *combinev1.RevisionOffer, bundle io.ReadSeeker) ([]byte, error) {
	if _, err := bundle.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	request, err := wire.Marshal(&combinev1.ImportRevisionRequest{
		IdempotencyKey: p.key, SourceFortId: p.sourceFort, OfferId: offer.GetOfferId(),
		ApprovedBaseRef:      "refs/heads/" + strings.TrimPrefix(p.baseBranch, "refs/heads/"),
		ExpectedBundleSha256: offer.GetBundleSha256(), ExpectedHeadSha: offer.GetHeadSha(),
	})
	if err != nil {
		return nil, err
	}
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	part := func(name, contentType string) (io.Writer, error) {
		return w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="` + name + `"`}, "Content-Type": {contentType}})
	}
	to, err := part("request", "application/json")
	if err == nil {
		_, err = to.Write(request)
	}
	if err == nil {
		_, err = part("bundle", "application/x-git-bundle")
	}
	if err != nil {
		return nil, err
	}
	head := bytes.Clone(form.Bytes())
	form.Reset()
	if err := w.Close(); err != nil {
		return nil, err
	}
	size := int64(len(head)) + offer.GetBundleSizeBytes() + int64(form.Len())
	return transferAnswer(target.Send(ctx, http.MethodPost, apiclient.RepoPath(p.repo)+"/revision-imports", w.FormDataContentType(), io.MultiReader(bytes.NewReader(head), bundle, &form), size))
}

// transferAnswer returns the JSON of an answer, or the refusal as an error.
func transferAnswer(resp *http.Response, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, transferRefused(resp)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxTransferAnswer+1))
	if err == nil && len(raw) > maxTransferAnswer {
		err = errors.New("the answer is too large")
	}
	return raw, err
}

func transferRefused(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxTransferAnswer))
	out := &apiclient.APIError{StatusCode: resp.StatusCode}
	var refused combinev1.RevisionTransferError
	if wire.Unmarshal(raw, &refused) == nil && refused.GetCode() != 0 {
		out.Message = strings.TrimPrefix(refused.GetCode().String(), "REVISION_TRANSFER_ERROR_CODE_")
		if refused.GetField() != "" {
			out.Message += " (" + refused.GetField() + ")"
		}
		if refused.GetExistingImportId() != "" {
			out.Message += ", see import " + refused.GetExistingImportId()
		}
	}
	return out
}
