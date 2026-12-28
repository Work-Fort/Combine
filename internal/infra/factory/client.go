// Package factory asks the Factory container registries in Combine's configuration, with
// the credential of whoever asks Combine. Combine has no access of its own there.
package factory

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	factoryv1 "github.com/Work-Fort/Proto/gen/go/workfort/factory/v1"
	"github.com/Work-Fort/Proto/wire"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/clienttls"
)

const (
	requestTimeout = 10 * time.Second
	maxBody        = 16 << 20
	// maxParallel bounds the requests to one Factory for one call.
	maxParallel = 8
	pageSize    = 200
	maxPages    = 100
)

// Config names the registries.
type Config struct {
	// Factories maps each factory_id to its base URL. Nothing else is ever connected to.
	Factories map[string]string
	// CACertFile is optional and adds to the system roots.
	CACertFile string
}

// Client implements domain.ImageRegistries.
type Client struct {
	urls map[string]string
	http *http.Client
}

var _ domain.ImageRegistries = (*Client)(nil)

// New validates cfg.
func New(cfg Config) (*Client, error) {
	c := &Client{urls: map[string]string{}}
	for id, base := range cfg.Factories {
		u, err := url.Parse(base)
		// Callers' tokens are sent there, so never without TLS.
		if id == "" || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("factory %q needs a plain https:// URL", id)
		}
		c.urls[id] = strings.TrimRight(base, "/")
	}
	var err error
	if c.http, err = clienttls.NewHTTPClient(cfg.CACertFile, requestTimeout); err != nil {
		return nil, fmt.Errorf("factory client: %w", err)
	}
	// A redirect must not take a token elsewhere.
	c.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c, nil
}

// statusError is an answer other than 200.
type statusError struct {
	status int
	body   factoryv1.FactoryError
}

func (e *statusError) Error() string { return fmt.Sprintf("factory returned status %d", e.status) }

func hasStatus(err error, status int) bool {
	var se *statusError
	return errors.As(err, &se) && se.status == status
}

// get reads path of one Factory into out.
func (c *Client) get(ctx context.Context, as domain.RegistryCredential, factoryID, path string, query url.Values, out proto.Message) error {
	base, ok := c.urls[factoryID]
	if !ok || as.Bearer() == "" {
		return domain.ErrNotFound
	}
	to := base + "/api/v1" + path
	if len(query) > 0 {
		to += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, to, nil)
	if err != nil {
		return errors.New("build factory request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+as.Bearer())
	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the address
		}
		return fmt.Errorf("ask factory: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fmt.Errorf("read factory response: %w", err)
	}
	if len(body) > maxBody {
		return fmt.Errorf("factory response exceeds %d bytes", maxBody)
	}
	if resp.StatusCode != http.StatusOK {
		se := &statusError{status: resp.StatusCode}
		_ = wire.Unmarshal(body, &se.body) // The status is enough.
		return se
	}
	if err := wire.Unmarshal(body, out); err != nil {
		return fmt.Errorf("malformed factory response: %w", err)
	}
	return nil
}

// Readable implements domain.ImageRegistries.
func (c *Client) Readable(ctx context.Context, as domain.RegistryCredential, targets []domain.ImageTarget) ([]domain.ImageTarget, error) {
	if as.Bearer() == "" {
		return nil, nil // Nobody that a Factory knows.
	}
	may := make([]bool, len(targets))
	g, ctx := errgroup.WithContext(ctx)
	for id := range c.urls {
		g.Go(func() error { return c.readable(ctx, as, id, targets, may) })
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	var out []domain.ImageTarget
	for i, t := range targets {
		if may[i] {
			out = append(out, t)
		}
	}
	return out, nil
}

// readable sets may for those targets of one Factory that the caller may read. It asks
// that Factory also if there are none.
func (c *Client) readable(ctx context.Context, as domain.RegistryCredential, factoryID string, targets []domain.ImageTarget, may []bool) error {
	_, err := c.namespaces(ctx, as, factoryID, 1, "")
	if hasStatus(err, http.StatusUnauthorized) {
		return nil // This Factory doesn't know the caller.
	}
	if err != nil {
		return err
	}
	gone := make([]bool, len(targets))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(maxParallel)
	for i, t := range targets {
		if t.FactoryID != factoryID {
			continue
		}
		g.Go(func() error {
			_, err := c.Repository(gctx, as, t)
			if errors.Is(err, domain.ErrNotFound) {
				gone[i] = true
				return nil
			}
			may[i] = err == nil
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	if !slices.Contains(gone, true) {
		return nil
	}
	// The repository was deleted, or the caller may not read it. Access to the whole
	// namespace includes what was in it.
	whole, err := c.readableNamespaces(ctx, as, factoryID)
	if err != nil {
		return err
	}
	for i, t := range targets {
		if gone[i] {
			may[i] = whole[t.NamespaceID]
		}
	}
	return nil
}

func (c *Client) namespaces(ctx context.Context, as domain.RegistryCredential, factoryID string, size int, token string) (*factoryv1.ListNamespacesResponse, error) {
	q := url.Values{"page_size": {strconv.Itoa(size)}}
	if token != "" {
		q.Set("page_token", token)
	}
	var out factoryv1.ListNamespacesResponse
	if err := c.get(ctx, as, factoryID, "/namespaces", q, &out); err != nil {
		return nil, err
	}
	if out.GetFactoryId() != factoryID {
		return nil, errors.New("another factory answered at the address of this one")
	}
	return &out, nil
}

// readableNamespaces returns the namespaces that the caller may read as a whole.
func (c *Client) readableNamespaces(ctx context.Context, as domain.RegistryCredential, factoryID string) (map[string]bool, error) {
	out := map[string]bool{}
	token := ""
	for range maxPages {
		page, err := c.namespaces(ctx, as, factoryID, pageSize, token)
		if err != nil {
			return nil, err
		}
		for _, n := range page.GetNamespaces() {
			// Without created_at the caller may only read a repository in it.
			if n.GetFactoryId() == factoryID && n.GetCreatedAt() != nil {
				out[n.GetNamespaceId()] = true
			}
		}
		if token = page.GetNextPageToken(); token == "" {
			return out, nil
		}
	}
	return nil, errors.New("factory has too many pages of namespaces")
}

func repositoryPath(t domain.ImageTarget) string {
	return "/repositories/" + url.PathEscape(t.ImageRepoID)
}

// Repository implements domain.ImageRegistries.
func (c *Client) Repository(ctx context.Context, as domain.RegistryCredential, t domain.ImageTarget) (*domain.ImageRepository, error) {
	var r factoryv1.ImageRepository
	if err := c.get(ctx, as, t.FactoryID, repositoryPath(t), nil, &r); err != nil {
		return nil, notFound(err)
	}
	if got := (domain.ImageTarget{FactoryID: r.GetFactoryId(), NamespaceID: r.GetNamespaceId(), ImageRepoID: r.GetImageRepoId()}); got != t {
		return nil, errors.New("factory answered for another image repository")
	}
	return &domain.ImageRepository{Target: t, Name: r.GetName(), FullName: r.GetFullName(), CreatedAt: timeOf(r.GetCreatedAt())}, nil
}

// Image implements domain.ImageRegistries.
func (c *Client) Image(ctx context.Context, as domain.RegistryCredential, t domain.ImageTarget, digest string) (*domain.ContainerImage, error) {
	var m factoryv1.ImageManifest
	if err := c.get(ctx, as, t.FactoryID, repositoryPath(t)+"/images/"+url.PathEscape(digest), nil, &m); err != nil {
		return nil, notFound(err)
	}
	return image(&m), nil
}

// Images implements domain.ImageRegistries.
func (c *Client) Images(ctx context.Context, as domain.RegistryCredential, t domain.ImageTarget, size int, token string) (*domain.ContainerImagePage, error) {
	q := url.Values{"page_size": {strconv.Itoa(size)}}
	if token != "" {
		q.Set("page_token", token)
	}
	var l factoryv1.ListImagesResponse
	if err := c.get(ctx, as, t.FactoryID, repositoryPath(t)+"/images", q, &l); err != nil {
		var se *statusError
		if errors.As(err, &se) && se.status == http.StatusBadRequest && se.body.GetField() == "page_token" {
			return nil, domain.ErrPageToken
		}
		return nil, notFound(err)
	}
	out := &domain.ContainerImagePage{RegistryOrigin: l.GetRegistryOrigin(), NextPageToken: l.GetNextPageToken()}
	for _, m := range l.GetImages() {
		i := image(m)
		if i.Target != t {
			return nil, errors.New("factory answered for another image repository")
		}
		out.Images = append(out.Images, i)
	}
	return out, nil
}

// notFound returns domain.ErrNotFound for a 404.
func notFound(err error) error {
	if hasStatus(err, http.StatusNotFound) {
		return domain.ErrNotFound
	}
	return err
}

func timeOf(t *timestamppb.Timestamp) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.AsTime()
}

func image(m *factoryv1.ImageManifest) *domain.ContainerImage {
	out := &domain.ContainerImage{
		Target:   domain.ImageTarget{FactoryID: m.GetFactoryId(), NamespaceID: m.GetNamespaceId(), ImageRepoID: m.GetImageRepoId()},
		FullName: m.GetFullName(), Digest: m.GetDigest(), MediaType: m.GetMediaType(), SizeBytes: m.GetSizeBytes(),
		PushedAt: timeOf(m.GetPushedAt()), PushedBy: m.GetPushedBy(), PullRef: m.GetPullRef(),
	}
	for _, t := range m.GetTags() {
		out.Tags = append(out.Tags, domain.ImageTag{
			Name: t.GetName(), PullRef: t.GetPullRef(), Protected: t.GetProtected(), UpdatedAt: timeOf(t.GetUpdatedAt()), PushedBy: t.GetPushedBy(),
		})
	}
	for _, p := range m.GetPlatforms() {
		out.Platforms = append(out.Platforms, domain.ImagePlatform{
			Digest: p.GetDigest(), OS: p.GetOs(), Architecture: p.GetArchitecture(), Variant: p.GetVariant(), MediaType: p.GetMediaType(), SizeBytes: p.GetSizeBytes(),
		})
	}
	if c := m.GetClientMetadata(); c != nil {
		out.Claims = &domain.ImageClaims{
			Annotations: c.GetAnnotations(), Labels: c.GetLabels(), ImportSourceRef: c.ImportSourceRef, ImportSourceDigest: c.ImportSourceDigest,
		}
	}
	return out
}
