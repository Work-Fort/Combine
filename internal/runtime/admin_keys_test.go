package runtime

import (
	"bytes"
	"crypto/ed25519"
	"slices"
	"strings"
	"testing"

	"charm.land/log/v2"
	gossh "golang.org/x/crypto/ssh"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

// testAdminKey returns an authorized key line and the ID of its identity.
func testAdminKey(t *testing.T, seed byte) (line, id string) {
	t.Helper()
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	pk, err := gossh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(gossh.MarshalAuthorizedKey(pk))),
		strings.TrimPrefix(gossh.FingerprintSHA256(pk), "SHA256:")
}

// Taking a key out of initial_admin_keys removes the admin mark at the next
// start, and only from identities that were made for such a key.
func TestSeedAdminKeyIdentities(t *testing.T) {
	keyA, idA := testAdminKey(t, 1)
	keyB, idB := testAdminKey(t, 2)
	_, idC := testAdminKey(t, 3)
	_, idD := testAdminKey(t, 4)

	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	// Admins that were not made for a key: a person, one with a matching
	// username only, one whose ID only looks like a fingerprint, and one with
	// a fingerprint as ID but another username.
	others := [][2]string{
		{"sub-ann", "ann"},
		{"sub-bob", "admin-key-" + idC[:12]},
		{idC[:20], "admin-key-" + idC[:11]},
		{"not-a-fingerprint", "admin-key-not-a-finger"},
		{idD, "dora"},
	}
	for _, o := range others {
		if _, err := st.UpsertIdentity(t.Context(), o[0], o[1], "", "user"); err != nil {
			t.Fatal(err)
		}
		if err := st.SetIdentityAdmin(t.Context(), o[0], true); err != nil {
			t.Fatal(err)
		}
	}

	// Each step is a start of the server on the same database.
	for _, step := range []struct {
		name         string
		keys         []string
		adminA       bool
		adminB       bool
		loggedRemove []string
	}{
		{"both listed", []string{keyA, keyB}, true, true, nil},
		{"one of two removed", []string{keyA}, true, false, []string{idB}},
		{"unchanged", []string{keyA}, true, false, nil},
		{"replaced by the other", []string{keyB}, false, true, []string{idA}},
		{"setting empty", nil, false, false, []string{idB}},
		{"key put back", []string{keyA}, true, false, nil},
		{"only key removed", nil, false, false, []string{idA}},
	} {
		var out bytes.Buffer
		cfg := &config.Config{InitialAdminKeys: step.keys}
		if err := seedAdminKeyIdentities(t.Context(), cfg, st, log.New(&out)); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}

		for id, want := range map[string]bool{idA: step.adminA, idB: step.adminB} {
			identity, err := st.GetIdentityByID(t.Context(), id)
			if err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
			if identity.IsAdmin != want {
				t.Errorf("%s: %s admin = %t, want %t", step.name, identity.Username, identity.IsAdmin, want)
			}
			if keys, err := st.ListIdentityPublicKeys(t.Context(), id); err != nil || len(keys) != 1 {
				t.Errorf("%s: %s has %d keys, %v; want 1", step.name, identity.Username, len(keys), err)
			}
			if logged := strings.Contains(out.String(), "username="+identity.Username); logged != slices.Contains(step.loggedRemove, id) {
				t.Errorf("%s: %s logged = %t; log: %s", step.name, identity.Username, logged, out.String())
			}
		}
		for _, o := range others {
			if identity, err := st.GetIdentityByID(t.Context(), o[0]); err != nil || !identity.IsAdmin {
				t.Errorf("%s: %s lost the admin mark (%v)", step.name, o[1], err)
			}
		}
	}
}
