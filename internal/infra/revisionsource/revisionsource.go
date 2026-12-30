// Package revisionsource asks the Combines of other Forts about the offers that they made to
// this one.
package revisionsource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/clienttls"
)

const (
	requestTimeout = 10 * time.Second
	maxBody        = 1 << 20
)

// Config names the trusted sources, by the ID of their Fort, and the client certificate that
// Combine shows them. Nothing else ever says where a source is.
type Config struct {
	// Sources are base URLs.
	Sources map[string]string
	// Identities are who Combine is at each source.
	Identities map[string]string
	CertFile   string
	KeyFile    string
	// CACertFile is optional and adds to the system roots.
	CACertFile string
}

// Client implements domain.RevisionSources.
type Client struct {
	cfg  Config
	urls map[string]string
}

var _ domain.RevisionSources = (*Client)(nil)

// New validates cfg. Certificates are read for every request, so rotated ones are picked up.
func New(cfg Config) (*Client, error) {
	c := &Client{cfg: cfg, urls: map[string]string{}}
	for fort, base := range cfg.Sources {
		u, err := url.Parse(base)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("source %q needs a plain https:// URL", fort)
		}
		if cfg.Identities[fort] == "" {
			return nil, fmt.Errorf("source %q needs the identity of this Combine there", fort)
		}
		c.urls[fort] = strings.TrimRight(base, "/")
	}
	for fort := range cfg.Identities {
		if c.urls[fort] == "" {
			return nil, fmt.Errorf("source %q has an identity but no URL", fort)
		}
	}
	if len(c.urls) > 0 && (cfg.CertFile == "" || cfg.KeyFile == "") {
		return nil, errors.New("a client certificate and key are required for the sources")
	}
	return c, nil
}

// Principal implements domain.RevisionSources.
func (c *Client) Principal(fortID string) (string, error) {
	if _, ok := c.urls[fortID]; !ok {
		return "", domain.ErrTransferPeer
	}
	return c.cfg.Identities[fortID], nil
}

// Offer implements domain.RevisionSources.
func (c *Client) Offer(ctx context.Context, fortID, offerID string) (*domain.RevisionOffer, error) {
	base, ok := c.urls[fortID]
	if !ok {
		return nil, domain.ErrTransferPeer
	}
	conf, err := clienttls.ClientTLSConfig(c.cfg.CertFile, c.cfg.KeyFile, c.cfg.CACertFile)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = conf
	defer tr.CloseIdleConnections()
	hc := &http.Client{
		Transport:     tr,
		Timeout:       requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/revision-offers/"+url.PathEscape(offerID), nil)
	if err != nil {
		return nil, errors.New("build source request")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the address
		}
		return nil, fmt.Errorf("ask the source: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, domain.ErrNotFound
	default:
		return nil, fmt.Errorf("the source returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("read offer: %w", err)
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("the offer exceeds %d bytes", maxBody)
	}
	var o combinev1.RevisionOffer
	if err := wire.Unmarshal(body, &o); err != nil {
		return nil, fmt.Errorf("malformed offer: %w", err)
	}
	return toDomain(&o), nil
}

var statuses = map[combinev1.RevisionOfferStatus]domain.OfferStatus{
	combinev1.RevisionOfferStatus_REVISION_OFFER_STATUS_ACTIVE:  domain.OfferActive,
	combinev1.RevisionOfferStatus_REVISION_OFFER_STATUS_REVOKED: domain.OfferRevoked,
	combinev1.RevisionOfferStatus_REVISION_OFFER_STATUS_EXPIRED: domain.OfferExpired,
}

func toDomain(o *combinev1.RevisionOffer) *domain.RevisionOffer {
	out := &domain.RevisionOffer{
		TransferRevision: domain.TransferRevision{
			OfferID: o.GetOfferId(), SourceFortID: o.GetSourceFortId(), SourceRepoID: o.GetSourceRepoId(),
			TargetFortID: o.GetTargetFortId(), TargetRepoID: o.GetTargetRepoId(), PeerPrincipal: o.GetPeerPrincipal(),
			BaseSHA: o.GetBaseSha(), HeadSHA: o.GetHeadSha(), HeadTree: o.GetHeadTreeSha(), Commits: o.GetCommitShas(),
			BundleSHA256: o.GetBundleSha256(), BundleSize: o.GetBundleSizeBytes(),
			DecompressedBytes: o.GetDecompressedBytes(), ObjectCount: int(o.GetObjectCount()),
		},
		Status: statuses[o.GetStatus()],
	}
	if t := o.GetExpiresAt(); t != nil {
		out.ExpiresAt = t.AsTime()
	}
	if t := o.GetRevokedAt(); t != nil {
		out.RevokedAt = t.AsTime()
		out.Status = domain.OfferRevoked
	}
	return out
}
