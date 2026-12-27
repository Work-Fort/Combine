package ssh

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm.land/log/v2"
	"charm.land/wish/v2"
	rm "charm.land/wish/v2/recover"
	"github.com/charmbracelet/keygen"
	"github.com/charmbracelet/ssh"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	gossh "golang.org/x/crypto/ssh"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

var (
	publicKeyCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "ssh",
		Name:      "public_key_auth_total",
		Help:      "The total number of public key auth requests",
	}, []string{"allowed"})

	keyboardInteractiveCounter = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "ssh",
		Name:      "keyboard_interactive_auth_total",
		Help:      "The total number of keyboard interactive auth requests",
	}, []string{"allowed"})
)

type userCAReloader struct {
	path    string
	mu      sync.RWMutex
	keys    []gossh.PublicKey
	modTime time.Time
	size    int64
}

func newUserCAReloader(path string) (*userCAReloader, error) {
	r := &userCAReloader{path: path}
	if err := r.reloadLocked(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *userCAReloader) Keys() ([]gossh.PublicKey, error) {
	st, err := os.Stat(r.path)
	if err != nil {
		r.mu.RLock()
		keys := r.keys
		r.mu.RUnlock()
		if len(keys) > 0 {
			return keys, nil
		}
		return nil, err
	}

	r.mu.RLock()
	unchanged := len(r.keys) > 0 && st.ModTime().Equal(r.modTime) && st.Size() == r.size
	keys := r.keys
	r.mu.RUnlock()
	if unchanged {
		return keys, nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.reloadLocked(); err != nil {
		if len(r.keys) > 0 {
			return r.keys, nil
		}
		return nil, err
	}
	return r.keys, nil
}

func (r *userCAReloader) reloadLocked() error {
	st, err := os.Stat(r.path)
	if err != nil {
		return fmt.Errorf("stat ssh user CA %s: %w", r.path, err)
	}
	data, err := os.ReadFile(r.path)
	if err != nil {
		return fmt.Errorf("read ssh user CA %s: %w", r.path, err)
	}
	var keys []gossh.PublicKey
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pk, _, _, _, err := gossh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			return fmt.Errorf("parse ssh user CA line in %s: %w", r.path, err)
		}
		keys = append(keys, pk)
	}
	if len(keys) == 0 {
		return fmt.Errorf("no valid CA keys in %s", r.path)
	}
	r.keys = keys
	r.modTime = st.ModTime()
	r.size = st.Size()
	return nil
}

// SSHServer is a SSH server that implements the git protocol.
type SSHServer struct { //nolint: revive
	srv    *ssh.Server
	cfg    *config.Config
	be     *backend.Backend
	ctx    context.Context
	logger *log.Logger
	userCA *userCAReloader
}

// NewSSHServer returns a new SSHServer.
func NewSSHServer(ctx context.Context) (*SSHServer, error) {
	cfg := config.FromContext(ctx)
	logger := log.FromContext(ctx).WithPrefix("ssh")
	datastore := domain.StoreFromContext(ctx)
	be := backend.FromContext(ctx)

	var err error
	s := &SSHServer{
		cfg:    cfg,
		ctx:    ctx,
		be:     be,
		logger: logger,
	}

	if cfg.SSH.UserCA != "" {
		s.userCA, err = newUserCAReloader(cfg.SSH.UserCA)
		if err != nil {
			return nil, fmt.Errorf("load ssh user CA: %w", err)
		}
	}

	mw := []wish.Middleware{
		rm.MiddlewareWithLogger(
			logger,
			// CLI middleware.
			CommandMiddleware,
			// Logging middleware.
			LoggingMiddleware,
			// Authentication middleware.
			AuthenticationMiddleware,
			// Context middleware.
			ContextMiddleware(cfg, datastore, be, policy.ProviderFromContext(ctx), provisioning.PushesFromContext(ctx), logger),
		),
	}

	opts := []ssh.Option{
		ssh.PublicKeyAuth(s.PublicKeyHandler),
		ssh.KeyboardInteractiveAuth(s.KeyboardInteractiveHandler),
		wish.WithAddress(cfg.SSH.ListenAddr),
		wish.WithHostKeyPath(cfg.SSH.KeyPath),
		wish.WithMiddleware(mw...),
	}

	// TODO: Support a real PTY in future version.
	opts = append(opts, ssh.EmulatePty())

	s.srv, err = wish.NewServer(opts...)
	if err != nil {
		return nil, err
	}

	if config.IsDebug() {
		s.srv.ServerConfigCallback = func(_ ssh.Context) *gossh.ServerConfig {
			return &gossh.ServerConfig{
				AuthLogCallback: func(conn gossh.ConnMetadata, method string, err error) {
					logger.Debug("authentication", "user", conn.User(), "method", method, "err", err)
				},
			}
		}
	}

	if cfg.SSH.MaxTimeout > 0 {
		s.srv.MaxTimeout = time.Duration(cfg.SSH.MaxTimeout) * time.Second
	}

	if cfg.SSH.IdleTimeout > 0 {
		s.srv.IdleTimeout = time.Duration(cfg.SSH.IdleTimeout) * time.Second
	}

	// Create client ssh key
	if _, err := os.Stat(cfg.SSH.ClientKeyPath); err != nil && os.IsNotExist(err) {
		_, err := keygen.New(cfg.SSH.ClientKeyPath, keygen.WithKeyType(keygen.Ed25519), keygen.WithWrite())
		if err != nil {
			return nil, fmt.Errorf("client ssh key: %w", err)
		}
	}

	return s, nil
}

// ListenAndServe starts the SSH server.
func (s *SSHServer) ListenAndServe() error {
	return s.srv.ListenAndServe()
}

// Serve starts the SSH server on the given net.Listener.
func (s *SSHServer) Serve(l net.Listener) error {
	return s.srv.Serve(l)
}

// Close closes the SSH server.
func (s *SSHServer) Close() error {
	return s.srv.Close()
}

// Shutdown gracefully shuts down the SSH server.
func (s *SSHServer) Shutdown(ctx context.Context) error {
	return s.srv.Shutdown(ctx)
}

func initializePermissions(ctx ssh.Context) {
	perms := ctx.Permissions()
	if perms == nil || perms.Permissions == nil {
		perms = &ssh.Permissions{Permissions: &gossh.Permissions{}}
	}
	if perms.Extensions == nil {
		perms.Extensions = make(map[string]string)
	}
}

// PublicKeyHandler handles public key and OpenSSH user certificate authentication.
func (s *SSHServer) PublicKeyHandler(ctx ssh.Context, pk ssh.PublicKey) (allowed bool) {
	if pk == nil {
		return false
	}

	initializePermissions(ctx)
	perms := ctx.Permissions()

	if cert, ok := pk.(*gossh.Certificate); ok {
		if s.userCA == nil {
			return false
		}
		caKeys, err := s.userCA.Keys()
		if err != nil || len(caKeys) == 0 {
			return false
		}
		if cert.CertType != gossh.UserCert || len(cert.ValidPrincipals) == 0 {
			return false
		}

		principal := cert.ValidPrincipals[0]
		if cert.SignatureKey == nil || !isTrustedCAKey(caKeys, cert.SignatureKey) {
			s.logger.Debug("ssh user certificate rejected: untrusted CA", "principal", principal)
			return false
		}
		checker := gossh.CertChecker{
			IsUserAuthority: func(authKey gossh.PublicKey) bool {
				return isTrustedCAKey(caKeys, authKey)
			},
		}
		if err := checker.CheckCert(principal, cert); err != nil {
			s.logger.Debug("ssh user certificate rejected", "principal", principal, "err", err)
			return false
		}

		perms.Extensions["cert-principal"] = principal
		perms.Extensions["pubkey-fp"] = gossh.FingerprintSHA256(pk)
		ctx.SetValue(ssh.ContextKeyPermissions, perms)
		return true
	}

	allowed = true
	perms.Extensions["pubkey-fp"] = gossh.FingerprintSHA256(pk)
	ctx.SetValue(ssh.ContextKeyPermissions, perms)

	return allowed
}

func isTrustedCAKey(caKeys []gossh.PublicKey, candidate gossh.PublicKey) bool {
	if candidate == nil {
		return false
	}
	candBytes := candidate.Marshal()
	for _, ca := range caKeys {
		if bytes.Equal(candBytes, ca.Marshal()) {
			return true
		}
	}
	return false
}

// KeyboardInteractiveHandler handles keyboard interactive authentication.
func (s *SSHServer) KeyboardInteractiveHandler(ctx ssh.Context, _ gossh.KeyboardInteractiveChallenge) bool {
	ac := s.be.AllowKeyless(ctx)
	keyboardInteractiveCounter.WithLabelValues(strconv.FormatBool(ac)).Inc()

	initializePermissions(ctx)
	perms := ctx.Permissions()

	if ac {
		perms.Extensions["pubkey-fp"] = ""
		ctx.SetValue(ssh.ContextKeyPermissions, perms)
	}
	return ac
}
