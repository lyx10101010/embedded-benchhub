package mesh

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"slices"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// A hub's directory is what its route says about its users: their names
// and kinds, and its last user renames. Other hubs move their grants on
// what it says, so it must be the hub's own word, not that of a neighbour
// passing the route on: routes themselves are not signed, and any
// neighbour may announce any hub ID. So the origin signs its directory,
// together with its name and ID and a version that only grows, with its
// mesh key. The route carries the public key, and the ID is the key's
// hash, so a receiver needs nothing but the route to check it.

// dirContext starts every signed directory, so that its signature can
// never be taken for that of anything else the key signs.
const dirContext = "benchhub mesh directory v1\n"

// signedDirectory is what the origin signs, as JSON after dirContext.
// Go writes a struct's fields in order, so both sides make the same bytes
// from the same values.
type signedDirectory struct {
	ID      string              `json:"id"`
	Hub     string              `json:"hub"`
	Version int64               `json:"version"`
	Users   []User              `json:"users"`
	Renames []config.UserRename `json:"renames"`
}

// directoryPayload is the bytes the directory of r is signed as. An
// absent list and an empty one are the same: JSON leaves out both.
func directoryPayload(r Route) []byte {
	d := signedDirectory{ID: r.ID, Hub: r.Hub, Version: r.DirVersion, Users: r.Users, Renames: r.Renames}
	if d.Users == nil {
		d.Users = []User{}
	}
	if d.Renames == nil {
		d.Renames = []config.UserRename{}
	}
	b, err := json.Marshal(d)
	if err != nil {
		panic(err)
	}
	return append([]byte(dirContext), b...)
}

// signDirectory signs the directory of r, which is for the hub of key,
// and sets its Key, Sig and size.
func signDirectory(key ed25519.PrivateKey, r *Route) {
	r.Key = base64.RawURLEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	r.Sig = base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, directoryPayload(*r)))
	r.dirSize = directorySize(*r)
}

// verifyDirectory reports whether the directory of r was signed by the
// hub r leads to: Key hashes to r.ID, and Sig is Key's signature of the
// directory with r.Hub and r.ID.
func verifyDirectory(r Route) bool {
	pub, err := base64.RawURLEncoding.Strict().DecodeString(r.Key)
	if err != nil || len(pub) != ed25519.PublicKeySize || config.HubIDOf(pub) != r.ID {
		return false
	}
	sig, err := base64.RawURLEncoding.Strict().DecodeString(r.Sig)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(pub, directoryPayload(r), sig)
}

// checkDirectory keeps the directory of a route a neighbour sent only
// when its origin signed it, and it is valid and within the limits, and
// it is not older than the newest directory of that hub seen since this
// hub started, nor another one of the same version: a hub moves grants
// on it, and passes it on unchanged. Otherwise the route is kept without
// it, so the hub stays reachable. A directory the same as the newest seen
// is not checked again. t.mu is not held: checking takes a while.
func (t *table) checkDirectory(r *Route) {
	if r.Sig == "" && r.Key == "" {
		// An older hub, or one whose directory did not fit: nothing
		// proves what it says.
		stripDirectory(r)
		return
	}
	t.dirMu.Lock()
	s, ok := t.seen[r.ID]
	t.dirMu.Unlock()
	switch {
	case ok && sameDirectory(*r, s):
		r.dirSize = s.dirSize
		return
	case ok && r.DirVersion <= s.DirVersion:
		// An older directory sent again, or another one under a version
		// the hub signed already: not its word now.
		stripDirectory(r)
		return
	case r.DirVersion < 0 || !slices.Equal(cleanUsers(r.Users), r.Users) || !slices.Equal(config.CleanRenames(r.Renames), r.Renames):
		// Not as this version would have made it.
		stripDirectory(r)
		return
	}
	valid := verifyDirectory(*r)
	t.dirMu.Lock()
	defer t.dirMu.Unlock()
	t.verified++
	if !valid {
		stripDirectory(r)
		return
	}
	r.dirSize = directorySize(*r)
	if s, ok := t.seen[r.ID]; ok && r.DirVersion <= s.DirVersion {
		// Another neighbour's was checked meanwhile.
		if !sameDirectory(*r, s) {
			stripDirectory(r)
		}
		return
	}
	d := Route{Hub: r.Hub, ID: r.ID}
	setDirectoryOf(&d, *r)
	t.seen[r.ID] = d
}

// pruneSeen forgets, once seen holds more than maxSeen hubs, those no
// route leads to. t.mu is held.
func (t *table) pruneSeen() {
	t.dirMu.Lock()
	defer t.dirMu.Unlock()
	if len(t.seen) <= maxSeen {
		return
	}
	routed := map[string]bool{}
	for _, routes := range t.rib {
		for k := range routes {
			routed[k.id] = true
		}
	}
	for id := range t.seen {
		if !routed[id] {
			delete(t.seen, id)
		}
	}
}

// sameDirectory reports whether a and b carry the same signed directory.
func sameDirectory(a, b Route) bool {
	return a.Sig == b.Sig && a.Key == b.Key && a.Hub == b.Hub && a.ID == b.ID && a.DirVersion == b.DirVersion &&
		slices.Equal(a.Users, b.Users) && slices.Equal(a.Renames, b.Renames)
}

// stripDirectory leaves r without a directory.
func stripDirectory(r *Route) {
	r.Users, r.Renames, r.DirVersion, r.Key, r.Sig, r.dirSize = nil, nil, 0, "", "", 0
}

// setDirectoryOf gives r the directory d carries.
func setDirectoryOf(r *Route, d Route) {
	r.Users, r.Renames = slices.Clone(d.Users), slices.Clone(d.Renames)
	r.DirVersion, r.Key, r.Sig, r.dirSize = d.DirVersion, d.Key, d.Sig, d.dirSize
}

// directorySize is how many bytes the directory of r adds to its route
// in JSON, with some to spare for the field names.
func directorySize(r Route) int {
	u, _ := json.Marshal(r.Users)
	n, _ := json.Marshal(r.Renames)
	return len(u) + len(n) + len(r.Key) + len(r.Sig) + len(`,"users":,"renames":,"dir_version":12345678901234567890,"key":"","sig":""`)
}
