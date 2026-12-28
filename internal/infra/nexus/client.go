// Package nexus asks the Nexus instances that Combine trusts about their jobs.
package nexus

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/clienttls"
)

const (
	requestTimeout = 10 * time.Second
	maxBody        = 16 << 20
)

// Config names the trusted instances, and the client certificate that Combine shows them.
type Config struct {
	// Authorities maps the identity of each Nexus, a DNS name in its server certificate, to
	// its base URL. The certificate must have that name, whatever host the URL has.
	Authorities map[string]string
	CertFile    string
	KeyFile     string
	// CACertFile is optional and adds to the system roots.
	CACertFile string
}

// Client implements domain.BuildJobs.
type Client struct {
	cfg  Config
	urls map[string]string
}

var _ domain.BuildJobs = (*Client)(nil)

// New validates cfg. Certificates are read for every request, so rotated ones are picked
// up.
func New(cfg Config) (*Client, error) {
	c := &Client{cfg: cfg, urls: map[string]string{}}
	for identity, base := range cfg.Authorities {
		u, err := url.Parse(base)
		if identity == "" || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("nexus %q needs a plain https:// URL", identity)
		}
		c.urls[identity] = strings.TrimRight(base, "/")
	}
	if len(c.urls) > 0 && (cfg.CertFile == "" || cfg.KeyFile == "") {
		return nil, errors.New("nexus client certificate and key are required")
	}
	return c, nil
}

// BuildJob implements domain.BuildJobs.
func (c *Client) BuildJob(ctx context.Context, authority, jobID string) (*domain.BuildJob, error) {
	base, ok := c.urls[authority]
	if !ok {
		return nil, domain.ErrNexusNotConfigured
	}
	conf, err := clienttls.ClientTLSConfig(c.cfg.CertFile, c.cfg.KeyFile, c.cfg.CACertFile)
	if err != nil {
		return nil, err
	}
	conf.ServerName = authority
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = conf
	defer tr.CloseIdleConnections()
	hc := &http.Client{
		Transport:     tr,
		Timeout:       requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/jobs/"+url.PathEscape(jobID), nil)
	if err != nil {
		return nil, errors.New("build nexus request")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		var name x509.HostnameError
		if errors.As(err, &name) {
			return nil, domain.ErrNexusIdentity
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the address
		}
		return nil, fmt.Errorf("ask nexus: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, domain.ErrNotFound
	default:
		return nil, fmt.Errorf("nexus returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("read nexus job: %w", err)
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("nexus response exceeds %d bytes", maxBody)
	}
	var job nexusv1.Job
	if err := wire.Unmarshal(body, &job); err != nil {
		return nil, fmt.Errorf("malformed nexus job: %w", err)
	}
	return toDomain(&job), nil
}

func toDomain(job *nexusv1.Job) *domain.BuildJob {
	out := &domain.BuildJob{ID: job.GetId(), Attempt: job.GetAttempt(), State: job.GetState(), ResolvedSourceCommit: job.GetResolvedSourceCommit()}
	if sink := job.GetSinkReceipt(); sink != nil {
		out.Sink = &domain.BuildSink{Type: sink.GetType(), Digest: sink.GetDigest()}
		if image := sink.GetOciImage(); image != nil {
			out.Sink.Image = &domain.BuildSinkImage{
				Target:    domain.ImageTarget{FactoryID: image.GetRegistryId(), NamespaceID: image.GetNamespaceId(), ImageRepoID: image.GetImageRepoId()},
				OutputKey: image.GetOutputKey(), MediaType: image.GetMediaType(), ManifestDigest: image.GetManifestDigest(),
			}
		}
	}
	return out
}
