// Package revisionfiles is the Git side of exact-revision transfers between Forts: it makes
// and checks bundles in isolated repositories, and keeps imported objects in a quarantine
// that Combine doesn't serve.
package revisionfiles

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// offerRef is the one ref of every bundle that Combine makes.
const offerRef = "refs/workfort/offer"

// Files implements domain.RevisionFiles. Below DataPath it uses
//
//	transfers/tmp/      isolated storage of the running calls
//	transfers/offers/   the bundles of offers
//	quarantine/         a bare repository for each import, by repository ID
//
// None of them is below the directory of the repositories that Combine serves.
type Files struct {
	DataPath string
	// RepoDir returns where a served repository is.
	RepoDir func(name string) string
}

var _ domain.RevisionFiles = Files{}

func (f Files) tmpDir() string    { return filepath.Join(f.DataPath, "transfers", "tmp") }
func (f Files) offersDir() string { return filepath.Join(f.DataPath, "transfers", "offers") }

func (f Files) quarantineDir(repoID int64) string {
	return filepath.Join(f.DataPath, "quarantine", strconv.FormatInt(repoID, 10))
}

const (
	bundleName  = "bundle"
	stagingName = "staging.git"
)

var safeName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// place returns the path of name in dir. Names come from Combine itself, so a wrong one is a
// fault.
func place(dir, name, suffix string) (string, error) {
	if !safeName.MatchString(name) {
		return "", fmt.Errorf("invalid transfer name %q", name)
	}
	return filepath.Join(dir, name+suffix), nil
}

func (f Files) newTmp() (string, error) {
	if err := os.MkdirAll(f.tmpDir(), 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(f.tmpDir(), "t")
}

// staging creates an empty repository in dir that can also read the objects of repo.
func (f Files) staging(ctx context.Context, dir, repo string) (gitDir, error) {
	objects, err := filepath.Abs(filepath.Join(f.RepoDir(repo), "objects"))
	if err != nil {
		return "", err
	}
	d := gitDir(filepath.Join(dir, stagingName))
	if err := os.RemoveAll(string(d)); err != nil {
		return "", err
	}
	if err := os.Mkdir(string(d), 0o700); err != nil {
		return "", err
	}
	if _, err := d.output(ctx, "init", "--quiet", "--bare", "--template=", "--object-format=sha1", "--ref-format=files"); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(string(d), "objects", "info"), 0o700); err != nil {
		return "", err
	}
	return d, os.WriteFile(d.alternates(), []byte(objects+"\n"), 0o600)
}

func (d gitDir) alternates() string { return filepath.Join(string(d), "objects", "info", "alternates") }

// pack returns the path of the only pack.
func (d gitDir) pack() (string, error) {
	packs, err := filepath.Glob(filepath.Join(string(d), "objects", "pack", "*.pack"))
	if err == nil && len(packs) != 1 {
		err = fmt.Errorf("found %d packs instead of one", len(packs))
	}
	if err != nil {
		return "", err
	}
	return packs[0], nil
}

// timed runs fn with the time limit. If that ends it, the refusal says so.
func timed(ctx context.Context, lim domain.TransferLimits, fn func(ctx context.Context) error) error {
	limited, cancel := context.WithTimeout(ctx, lim.Verification)
	defer cancel()
	err := fn(limited)
	var refused *domain.TransferError
	if err != nil && !errors.As(err, &refused) && limited.Err() != nil && ctx.Err() == nil {
		return domain.RefuseTransfer(domain.TransferLimitExceeded, domain.TransferLimitTime)
	}
	return err
}

// errTooLarge stops writing a bundle.
var errTooLarge = domain.RefuseTransfer(domain.TransferLimitExceeded, domain.TransferLimitBundle)

// save writes at most limit bytes to a new file, and returns their number and SHA-256.
func save(name string, r io.Reader, limit int64) (int64, string, error) {
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, "", err
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, sum), io.LimitReader(r, limit+1))
	if err == nil && n > limit {
		err = errTooLarge
	}
	if err == nil {
		err = file.Sync()
	}
	return n, hex.EncodeToString(sum.Sum(nil)), errors.Join(err, file.Close())
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// MakeOffer implements domain.RevisionFiles.
func (f Files) MakeOffer(ctx context.Context, repo, offerID, base, head string, lim domain.TransferLimits) (*domain.TransferBundle, error) {
	to, err := place(f.offersDir(), offerID, ".bundle")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(f.offersDir(), 0o700); err != nil {
		return nil, err
	}
	dir, err := f.newTmp()
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir) //nolint:errcheck
	var out *domain.TransferBundle
	err = timed(ctx, lim, func(ctx context.Context) error {
		b := &domain.ReceivedBundle{Name: filepath.Base(dir)}
		if err := f.export(ctx, dir, repo, base, head, lim, b); err != nil {
			return err
		}
		out, err = f.inspect(ctx, repo, b, base, head, lim)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := os.Rename(filepath.Join(dir, bundleName), to); err != nil {
		return nil, err
	}
	return out, syncDir(f.offersDir())
}

// export writes the bundle of base..head.
func (f Files) export(ctx context.Context, dir, repo, base, head string, lim domain.TransferLimits, b *domain.ReceivedBundle) error {
	d, err := f.staging(ctx, dir, repo)
	if err != nil {
		return err
	}
	for _, c := range []struct{ field, id string }{{"base_sha", base}, {"head_sha", head}} {
		if ok, err := d.isCommit(ctx, c.id); err != nil {
			return err
		} else if !ok {
			return domain.RefuseTransfer(domain.TransferInvalidRequest, c.field)
		}
	}
	if none, err := d.isAncestor(ctx, head, base); err != nil {
		return err
	} else if none {
		return domain.RefuseTransfer(domain.TransferEmptyRange, "")
	}
	if ok, err := d.isAncestor(ctx, base, head); err != nil {
		return err
	} else if !ok {
		return domain.RefuseTransfer(domain.TransferNonLinearHistory, "")
	}
	commits, err := d.chain(ctx, base, head, func(string) bool { return true }, lim.Commits)
	if err != nil {
		return err
	}
	if err := (&domain.TransferBundle{Commits: commits}).CheckChain(base, head, lim); err != nil {
		return err
	}
	wanted, known, err := d.objects(ctx, base, head, lim.Objects)
	if err != nil {
		return err
	}
	if len(wanted) > lim.Objects {
		return domain.RefuseTransfer(domain.TransferLimitExceeded, domain.TransferLimitObjects)
	}
	if _, err := d.output(ctx, "update-ref", offerRef, head); err != nil {
		return err
	}
	// Git leaves out what the files of base have, but not what only its history has.
	revs := offerRef + "\n^" + base + "\n"
	for _, id := range known {
		revs += "^" + id + "\n"
	}
	return d.run(ctx, strings.NewReader(revs), func(r io.Reader) error {
		b.Size, b.SHA256, err = save(filepath.Join(dir, bundleName), r, lim.BundleBytes)
		return err
	}, "bundle", "create", "--quiet", "--version=2", "-", "--stdin")
}

// OpenOffer implements domain.RevisionFiles.
func (f Files) OpenOffer(offerID string) (io.ReadCloser, error) {
	name, err := place(f.offersDir(), offerID, ".bundle")
	if err != nil {
		return nil, err
	}
	file, err := os.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return file, nil
}

// RemoveOffer implements domain.RevisionFiles.
func (f Files) RemoveOffer(offerID string) error {
	name, err := place(f.offersDir(), offerID, ".bundle")
	if err != nil {
		return err
	}
	if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// list returns the names in dir that end with suffix, without it.
func list(dir, suffix string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []string
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), suffix); ok && safeName.MatchString(name) {
			out = append(out, name)
		}
	}
	return out, err
}

// OfferIDs implements domain.RevisionFiles.
func (f Files) OfferIDs() ([]string, error) { return list(f.offersDir(), ".bundle") }

// Receive implements domain.RevisionFiles.
func (f Files) Receive(_ context.Context, r io.Reader, limit int64) (*domain.ReceivedBundle, error) {
	dir, err := f.newTmp()
	if err != nil {
		return nil, err
	}
	b := &domain.ReceivedBundle{Name: filepath.Base(dir)}
	if b.Size, b.SHA256, err = save(filepath.Join(dir, bundleName), r, limit); err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	return b, nil
}

// Discard implements domain.RevisionFiles.
func (f Files) Discard(b *domain.ReceivedBundle) error {
	dir, err := place(f.tmpDir(), b.Name, "")
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// Inspect implements domain.RevisionFiles.
func (f Files) Inspect(ctx context.Context, repo string, b *domain.ReceivedBundle, base, head string, lim domain.TransferLimits) (*domain.TransferBundle, error) {
	var out *domain.TransferBundle
	err := timed(ctx, lim, func(ctx context.Context) (err error) {
		out, err = f.inspect(ctx, repo, b, base, head, lim)
		return err
	})
	return out, err
}

func (f Files) inspect(ctx context.Context, repo string, b *domain.ReceivedBundle, base, head string, lim domain.TransferLimits) (*domain.TransferBundle, error) {
	dir, err := place(f.tmpDir(), b.Name, "")
	if err != nil {
		return nil, err
	}
	file, err := os.Open(filepath.Join(dir, bundleName))
	if err != nil {
		return nil, err
	}
	defer file.Close() //nolint:errcheck
	out := &domain.TransferBundle{SHA256: b.SHA256, Size: b.Size}
	length, err := scanBundle(file, out, base, head, lim)
	if err != nil {
		return nil, err
	}
	d, err := f.staging(ctx, dir, repo)
	if err != nil {
		return nil, err
	}
	// This checks every object against its ID. A thin pack gets the objects that complete
	// it added at its end, from the repository here.
	if _, err := d.indexPack(ctx, file, "--fix-thin"); isGitError(err) {
		if strings.Contains(err.Error(), "unresolved delta") {
			return nil, &domain.TransferError{Reason: domain.TransferUnexpectedObjects, Cause: err}
		}
		return nil, &domain.TransferError{Reason: domain.TransferInvalidRequest, Field: "bundle", Cause: err}
	} else if err != nil {
		return nil, err
	}
	sent := map[string]bool{}
	if out.ObjectCount > 0 {
		if sent, err = d.packed(ctx, length-packTrailer); err != nil {
			return nil, err
		}
		if len(sent) != out.ObjectCount || !sent[head] {
			return nil, domain.RefuseTransfer(domain.TransferUnexpectedObjects, "")
		}
	}
	if out.Commits, err = d.chain(ctx, base, head, func(id string) bool { return sent[id] }, lim.Commits); err != nil {
		return nil, unreadable(err)
	}
	if err := out.CheckChain(base, head, lim); err != nil {
		return nil, err
	}
	wanted, _, err := d.objects(ctx, base, head, lim.Objects)
	if err != nil {
		return nil, unreadable(err)
	}
	out.UnexpectedObjects = len(wanted) != len(sent)
	for id := range wanted {
		out.UnexpectedObjects = out.UnexpectedObjects || !sent[id]
	}
	if !out.UnexpectedObjects {
		if err := d.markUnsafe(ctx, out.Commits); err != nil {
			return nil, unreadable(err)
		}
	}
	return out, out.Check(base, head, lim)
}

// unreadable is the refusal if Git can't follow the objects of a bundle, because some are
// missing or have another type than they should.
func unreadable(err error) error {
	if isGitError(err) {
		return &domain.TransferError{Reason: domain.TransferUnexpectedObjects, Cause: err}
	}
	return err
}

// indexPack adds a pack and returns Git's name for it.
func (d gitDir) indexPack(ctx context.Context, pack io.Reader, args ...string) (string, error) {
	var out []byte
	err := d.run(ctx, pack, func(r io.Reader) (err error) {
		out, err = io.ReadAll(r)
		return err
	}, append([]string{"index-pack", "--stdin"}, args...)...)
	_, name, _ := strings.Cut(strings.TrimSpace(string(out)), "\t")
	return name, err
}

// Quarantine implements domain.RevisionFiles.
func (f Files) Quarantine(ctx context.Context, b *domain.ReceivedBundle, repoID int64, importID, head string) error {
	dir, err := place(f.tmpDir(), b.Name, "")
	if err != nil {
		return err
	}
	to, err := place(f.quarantineDir(repoID), importID, ".git")
	if err != nil {
		return err
	}
	d := gitDir(filepath.Join(dir, stagingName))
	if _, err := d.output(ctx, "update-ref", domain.QuarantineRef(importID), head); err != nil {
		return err
	}
	if err := os.Remove(d.alternates()); err != nil {
		return err
	}
	if err := os.MkdirAll(f.quarantineDir(repoID), 0o700); err != nil {
		return err
	}
	if err := os.Rename(string(d), to); err != nil {
		return err
	}
	return syncDir(f.quarantineDir(repoID))
}

// QuarantinedIDs implements domain.RevisionFiles.
func (f Files) QuarantinedIDs(repoID int64) ([]string, error) {
	return list(f.quarantineDir(repoID), ".git")
}

// RemoveQuarantined implements domain.RevisionFiles.
func (f Files) RemoveQuarantined(repoID int64, importID string) error {
	dir, err := place(f.quarantineDir(repoID), importID, ".git")
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// PromoteImport implements domain.RevisionFiles.
func (f Files) PromoteImport(ctx context.Context, repoID int64, importID, repo, branch, head string) error {
	from, err := place(f.quarantineDir(repoID), importID, ".git")
	if err != nil {
		return err
	}
	d, ref := gitDir(f.RepoDir(repo)), "refs/heads/"+branch
	if done, err := d.branchAt(ctx, ref, head); err != nil || done {
		return err
	}
	pack, err := gitDir(from).pack()
	if err != nil {
		return fmt.Errorf("read quarantine: %w", err)
	}
	file, err := os.Open(pack)
	if err != nil {
		return err
	}
	defer file.Close() //nolint:errcheck
	// Until the branch is there, the .keep file stops housekeeping from dropping the pack.
	name, err := d.indexPack(ctx, file, "--keep=combine transfer "+importID)
	if err != nil {
		return err
	}
	if fullID.MatchString(name) {
		defer os.Remove(filepath.Join(string(d), "objects", "pack", "pack-"+name+".keep")) //nolint:errcheck
	}
	if _, err := d.output(ctx, "rev-list", "--objects", "--quiet", head, "--not", "--all"); err != nil {
		return fmt.Errorf("the repository lacks objects that the import needs: %w", err)
	}
	_, err = d.output(ctx, "update-ref", ref, head, domain.ZeroOID)
	if !isGitError(err) {
		return err
	}
	// Somebody else was faster, or a branch has a name that excludes this one.
	if done, conflict := d.branchAt(ctx, ref, head); conflict != nil || done {
		return conflict
	}
	if said := err.Error(); strings.Contains(said, "cannot lock ref") || strings.Contains(said, "cannot create") {
		return domain.ErrRefConflict
	}
	return err
}

// branchAt reports whether ref is at id. It returns ErrRefConflict if it is elsewhere.
func (d gitDir) branchAt(ctx context.Context, ref, id string) (bool, error) {
	at, err := d.output(ctx, "for-each-ref", "--format=%(refname) %(objectname)", ref)
	if err != nil {
		return false, err
	}
	for line := range strings.Lines(at) {
		name, at, _ := strings.Cut(strings.TrimSpace(line), " ")
		if name == ref {
			if at != id {
				return false, domain.ErrRefConflict
			}
			return true, nil
		}
	}
	return false, nil
}

// Clean implements domain.RevisionFiles.
func (f Files) Clean() error { return os.RemoveAll(f.tmpDir()) }
