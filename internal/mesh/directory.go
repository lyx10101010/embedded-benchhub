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
// when its origin signed it, and it is valid and within the limits: a
// hub moves grants on it, and passes it on unchanged. Otherwise the route
// is kept without it, so the hub stays reachable. prev is the route of
// the same hub the neighbour sent before; when its directory is the same
// it was checked then.
func checkDirectory(r *Route, prev Route) {
	switch {
	case r.Sig == "" && r.Key == "":
		// An older hub, or one whose directory did not fit: nothing
		// proves what it says.
		stripDirectory(r)
	case prev.Sig != "" && sameDirectory(*r, prev):
		r.dirSize = prev.dirSize
	case r.DirVersion < 0 || !verifyDirectory(*r):
		stripDirectory(r)
	case !slices.Equal(cleanUsers(r.Users), r.Users) || !slices.Equal(config.CleanRenames(r.Renames), r.Renames):
		// Signed, but not as this version would have made it.
		stripDirectory(r)
	default:
		r.dirSize = directorySize(*r)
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
