package harness

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/pem"
	"fmt"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib"
	"golang.org/x/crypto/ssh"
)

// Ports are handed out from below the range that the kernel uses for outgoing
// connections and for listeners on port 0 (from 32768 on Linux), so that nothing
// takes a port between FreePort and its use, or while a daemon restarts.
const (
	firstPort = 20000
	lastPort  = 32000
)

var (
	portsMu   sync.Mutex
	usedPorts = map[int]bool{}
)

// FreePort returns a free TCP address on localhost. It never returns the same
// one twice, so parallel tests don't get each other's.
func FreePort() string {
	portsMu.Lock()
	defer portsMu.Unlock()
	for range 1000 {
		port := firstPort + mathrand.IntN(lastPort-firstPort)
		if usedPorts[port] {
			continue
		}
		addr := fmt.Sprintf("127.0.0.1:%d", port)
		l, err := net.Listen("tcp", addr)
		if err != nil {
			continue
		}
		l.Close()
		usedPorts[port] = true
		return addr
	}
	panic("failed to get free port")
}

// ShortenRaceExit makes the race-enabled binaries that the tests start exit
// after 50ms instead of the race detector's default of 1s. A push runs four
// hooks, so the default costs over 4s per push. Call it from TestMain.
func ShortenRaceExit() {
	opts := os.Getenv("GORACE")
	if strings.Contains(opts, "atexit_sleep_ms") {
		return
	}
	if err := os.Setenv("GORACE", strings.TrimSpace(opts+" atexit_sleep_ms=50")); err != nil {
		panic("setenv: " + err.Error())
	}
}

// GenerateSSHKey generates an ed25519 SSH key pair in dir.
func GenerateSSHKey(dir string) (pubKeyPath, privKeyPath string, err error) {
	pubKey, privKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("generate key: %w", err)
	}

	signer, err := ssh.NewSignerFromKey(privKey)
	if err != nil {
		return "", "", fmt.Errorf("new signer: %w", err)
	}

	// Marshal private key in OpenSSH format
	privPEM, err := ssh.MarshalPrivateKey(privKey, "")
	if err != nil {
		return "", "", fmt.Errorf("marshal private key: %w", err)
	}

	privKeyPath = filepath.Join(dir, "id_ed25519")
	if err := os.WriteFile(privKeyPath, pem.EncodeToMemory(privPEM), 0o600); err != nil {
		return "", "", fmt.Errorf("write private key: %w", err)
	}

	// Marshal public key in authorized_keys format
	sshPub, err := ssh.NewPublicKey(pubKey)
	if err != nil {
		return "", "", fmt.Errorf("new public key: %w", err)
	}
	_ = signer // used indirectly via sshPub

	pubKeyPath = filepath.Join(dir, "id_ed25519.pub")
	if err := os.WriteFile(pubKeyPath, ssh.MarshalAuthorizedKey(sshPub), 0o644); err != nil {
		return "", "", fmt.Errorf("write public key: %w", err)
	}

	return pubKeyPath, privKeyPath, nil
}

// Daemon represents a running combine server.
type Daemon struct {
	SSHAddr     string
	HTTPAddr    string
	DataDir     string
	PrivKeyPath string
	SignJWT     func(id, username, displayName, userType string) string
	dsn         string // own Postgres database, or empty for SQLite in DataDir
	cmd         *exec.Cmd
	stderrFile  *os.File // *os.File (not bytes.Buffer) — see hardening notes
	jwksStop    func()
}

// StderrPath returns the path of the daemon's stderr temp file (for diagnostics).
func (d *Daemon) StderrPath() string {
	if d.stderrFile == nil {
		return ""
	}
	return d.stderrFile.Name()
}

// DataEnv returns the environment that points an offline command at the daemon's
// data directory and database.
func (d *Daemon) DataEnv() []string {
	env := []string{"COMBINE_DATA_PATH=" + d.DataDir}
	if d.dsn != "" {
		env = append(env, "COMBINE_DB_DATA_SOURCE="+d.dsn)
	}
	return env
}

// StartDaemon starts a combine server and waits for it to become ready.
func StartDaemon(t *testing.T, binary string) *Daemon {
	return StartDaemonWithEnv(t, binary, nil)
}

// StartDaemonWithEnv starts a combine server with extra environment overrides.
func StartDaemonWithEnv(t *testing.T, binary string, extraEnv []string) *Daemon {
	t.Helper()

	dataDir := t.TempDir()

	pubKeyPath, privKeyPath, err := GenerateSSHKey(dataDir)
	if err != nil {
		t.Fatalf("generate ssh key: %v", err)
	}

	pubKeyBytes, err := os.ReadFile(pubKeyPath)
	if err != nil {
		t.Fatalf("read public key: %v", err)
	}

	sshAddr := FreePort()
	httpAddr := FreePort()

	// Start OIDC discovery + JWKS stub
	jwksAddr, jwksStop, signJWT := StartJWKSStub()

	env := append(os.Environ(),
		"COMBINE_DATA_PATH="+dataDir,
		// In local mode the key and freshness mark for forge tokens are there.
		"XDG_STATE_HOME="+t.TempDir(),
		"COMBINE_INITIAL_ADMIN_KEYS="+strings.TrimSpace(string(pubKeyBytes)),
		"COMBINE_SSH_LISTEN_ADDR="+sshAddr,
		"COMBINE_HTTP_LISTEN_ADDR="+httpAddr,
		"COMBINE_HTTP_PUBLIC_URL=http://"+httpAddr,
		"COMBINE_STATS_ENABLED=false",
		"COMBINE_TESTRUN=true",
		"COMBINE_OIDC_ISSUER=http://"+jwksAddr,
		"COMBINE_OIDC_CLIENT_ID=combine",
		"COMBINE_HTTP_CORS_ALLOWED_METHODS=GET,HEAD,POST,PUT,PATCH,DELETE,OPTIONS",
	)
	// Any other COMBINE_DB_* settings reach the daemon through os.Environ().
	dsn := ""
	if os.Getenv("COMBINE_DB_DRIVER") == "postgres" {
		dsn = createPostgresDB(t)
		env = append(env, "COMBINE_DB_DATA_SOURCE="+dsn)
	}
	env = append(env, extraEnv...)

	stderrFile, err := os.CreateTemp("", "combine-e2e-stderr-*")
	if err != nil {
		t.Fatalf("create stderr temp file: %v", err)
	}
	cmd := newCommand(binary, env, stderrFile)

	if err := cmd.Start(); err != nil {
		stderrFile.Close()
		os.Remove(stderrFile.Name())
		t.Fatalf("start daemon: %v", err)
	}

	d := &Daemon{
		SSHAddr:     sshAddr,
		HTTPAddr:    httpAddr,
		DataDir:     dataDir,
		PrivKeyPath: privKeyPath,
		SignJWT:     signJWT,
		dsn:         dsn,
		cmd:         cmd,
		stderrFile:  stderrFile,
		jwksStop:    jwksStop,
	}

	d.waitReady(t, http.StatusOK)

	t.Cleanup(func() { stopDaemon(t, d) })

	return d
}

// newCommand prepares a run of the daemon that logs to stderrFile.
//
// *os.File (not bytes.Buffer) so exec.Cmd does not create a copy goroutine;
// Setpgid puts the daemon and any descendants in a fresh process group;
// WaitDelay force-closes any inherited fds after the daemon exits. See the
// orphan-process hardening section of go-service-architecture.
func newCommand(binary string, env []string, stderrFile *os.File) *exec.Cmd {
	cmd := exec.Command(binary, "serve")
	cmd.Env = env
	cmd.Stdout = stderrFile
	cmd.Stderr = stderrFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 10 * time.Second
	return cmd
}

// waitReady polls until the daemon reports health status want. If it doesn't, the daemon
// is killed and the test fails.
func (d *Daemon) waitReady(t *testing.T, want int) {
	t.Helper()
	readyURL := fmt.Sprintf("http://%s/v1/health", d.HTTPAddr)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(readyURL)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == want {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(-d.cmd.Process.Pid, syscall.SIGKILL)
	_ = d.cmd.Wait()
	stderrBytes, _ := os.ReadFile(d.stderrFile.Name())
	d.stderrFile.Close()
	os.Remove(d.stderrFile.Name())
	t.Fatalf("daemon not ready after 15s, stderr:\n%s", stderrBytes)
}

// Restart stops the daemon and starts it again on the same data and addresses,
// with extra environment overrides. The log continues in the same file.
func (d *Daemon) Restart(t *testing.T, extraEnv ...string) {
	t.Helper()
	d.restart(t, http.StatusOK, extraEnv)
}

// RestartDegraded is Restart for a daemon that is expected to come up with a
// health warning.
func (d *Daemon) RestartDegraded(t *testing.T, extraEnv ...string) {
	t.Helper()
	d.restart(t, 218, extraEnv)
}

func (d *Daemon) restart(t *testing.T, want int, extraEnv []string) {
	t.Helper()
	d.terminate()
	d.cmd = newCommand(d.cmd.Path, append(d.cmd.Env, extraEnv...), d.stderrFile)
	if err := d.cmd.Start(); err != nil {
		t.Fatalf("restart daemon: %v", err)
	}
	d.waitReady(t, want)
}

// Log returns what the daemon has logged so far, across restarts.
func (d *Daemon) Log(t *testing.T) string {
	t.Helper()
	out, err := os.ReadFile(d.stderrFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// terminate sends SIGTERM to the daemon's process group, waits up to 10s, then
// kills the group.
func (d *Daemon) terminate() {
	if d.cmd.Process == nil {
		return
	}
	pgid := d.cmd.Process.Pid
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	done := make(chan error, 1)
	go func(cmd *exec.Cmd) { done <- cmd.Wait() }(d.cmd)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		<-done
	}
}

// stopDaemon signals the daemon's process group with SIGTERM, waits
// up to 10s, then SIGKILLs the group. Reads the stderr temp file,
// reports DATA RACE if present, and removes the temp file.
func stopDaemon(t *testing.T, d *Daemon) {
	t.Helper()
	d.terminate()
	if d.jwksStop != nil {
		d.jwksStop()
	}
	var stderrBytes []byte
	if d.stderrFile != nil {
		stderrBytes, _ = os.ReadFile(d.stderrFile.Name())
		d.stderrFile.Close()
		os.Remove(d.stderrFile.Name())
	}
	if bytes.Contains(stderrBytes, []byte("DATA RACE")) {
		t.Errorf("data race detected in daemon stderr:\n%s", stderrBytes)
	}
}

// GitInit initializes a git repository in dir.
func GitInit(t *testing.T, dir string) {
	t.Helper()
	runGit(t, dir, nil, "init")
	runGit(t, dir, nil, "config", "user.email", "test@test.com")
	runGit(t, dir, nil, "config", "user.name", "Test")
	runGit(t, dir, nil, "checkout", "-b", "main")
}

// GitAddCommit adds a file and commits.
func GitAddCommit(t *testing.T, dir, filename, content, message string) {
	t.Helper()
	if content != "" {
		path := filepath.Join(dir, filename)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write file: %v", err)
		}
	}
	runGit(t, dir, nil, "add", ".")
	runGit(t, dir, nil, "commit", "-m", message)
}

// GitAddRemote adds a remote to the repo.
func GitAddRemote(t *testing.T, dir, name, url string) {
	t.Helper()
	runGit(t, dir, nil, "remote", "add", name, url)
}

// GitPush pushes via SSH with the given key.
func GitPush(t *testing.T, dir, privKeyPath string, args ...string) {
	t.Helper()
	env := sshEnv(privKeyPath)
	a := append([]string{"push"}, args...)
	runGit(t, dir, env, a...)
}

// GitPushExpectFail pushes via SSH and expects failure.
func GitPushExpectFail(t *testing.T, dir, privKeyPath string, args ...string) {
	t.Helper()
	env := sshEnv(privKeyPath)
	a := append([]string{"push"}, args...)
	runGitExpectFail(t, dir, env, a...)
}

// GitCloneSSH clones a repo over SSH.
func GitCloneSSH(t *testing.T, url, privKeyPath, destDir string) {
	t.Helper()
	env := sshEnv(privKeyPath)
	cmd := exec.Command("git", "clone", url, destDir)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git clone ssh failed: %v\n%s", err, out)
	}
}

// GitCloneSSHExpectFail clones over SSH and expects failure.
func GitCloneSSHExpectFail(t *testing.T, url, privKeyPath, destDir string) {
	t.Helper()
	env := sshEnv(privKeyPath)
	cmd := exec.Command("git", "clone", url, destDir)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected git clone ssh to fail, but it succeeded:\n%s", out)
	}
}

// GitCloneHTTP clones a repo over HTTP.
func GitCloneHTTP(t *testing.T, url, destDir string) {
	t.Helper()
	cmd := exec.Command("git", "clone", url, destDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git clone http failed: %v\n%s", err, out)
	}
}

// GitCloneHTTPExpectFail clones over HTTP and expects failure.
func GitCloneHTTPExpectFail(t *testing.T, url, destDir string) {
	t.Helper()
	cmd := exec.Command("git", "clone", url, destDir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected git clone http to fail, but it succeeded:\n%s", out)
	}
}

// GitLog returns the git log output.
func GitLog(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("git", "log")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git log failed: %v", err)
	}
	return string(out)
}

// GitCheckoutBranch creates and checks out a new branch.
func GitCheckoutBranch(t *testing.T, dir, branch string) {
	t.Helper()
	runGit(t, dir, nil, "checkout", "-b", branch)
}

// GitPushBranch pushes a branch via SSH with the given key.
func GitPushBranch(t *testing.T, dir, keyPath, remote, branch string) {
	t.Helper()
	env := sshEnv(keyPath)
	runGit(t, dir, env, "push", remote, branch)
}

func sshEnv(privKeyPath string) []string {
	return []string{
		fmt.Sprintf("GIT_SSH_COMMAND=ssh -i %s -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null", privKeyPath),
	}
}

func runGit(t *testing.T, dir string, extraEnv []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if extraEnv != nil {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}

func runGitExpectFail(t *testing.T, dir string, extraEnv []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if extraEnv != nil {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected git %v to fail, but it succeeded:\n%s", args, out)
	}
}

// createPostgresDB creates an empty database next to the one that
// COMBINE_DB_DATA_SOURCE names, and drops it when the test ends. Each daemon gets
// its own, so tests can run in parallel. It returns the new database's DSN.
func createPostgresDB(t *testing.T) string {
	t.Helper()
	envDSN := os.Getenv("COMBINE_DB_DATA_SOURCE")
	if envDSN == "" {
		t.Fatal("COMBINE_DB_DRIVER=postgres but COMBINE_DB_DATA_SOURCE is empty")
	}
	// Errors must not include the DSN, which has a password.
	u, err := url.Parse(envDSN)
	if err != nil {
		t.Fatal("COMBINE_DB_DATA_SOURCE is not a URL")
	}
	name := strings.TrimPrefix(u.Path, "/") + "_" + strings.ToLower(rand.Text()[:12])
	u.Path = "/" + name

	exec := func(query string) error {
		db, err := sql.Open("pgx", envDSN)
		if err != nil {
			return err
		}
		defer db.Close()
		_, err = db.Exec(query)
		return err
	}
	quoted := pgx.Identifier{name}.Sanitize()
	if err := exec("CREATE DATABASE " + quoted); err != nil {
		t.Fatalf("create database %s: %v", name, err)
	}
	t.Cleanup(func() {
		if err := exec("DROP DATABASE " + quoted + " WITH (FORCE)"); err != nil {
			t.Errorf("drop database %s: %v", name, err)
		}
	})
	return u.String()
}
