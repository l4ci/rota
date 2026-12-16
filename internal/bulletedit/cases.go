package bulletedit

import "github.com/l4ci/rota/internal/bulletfmt"

// HitBullets are the bullet titles a store seeds before it runs HitCases.
// "Delta" and "delta" share a title up to case.
var HitBullets = []string{"Alpha", "Gamma", "Delta", "delta"}

// HitCase is one hit both stores must answer the same way: the typed title and
// the title the bullet is stored under, or the sentinel that refuses it.
type HitCase struct {
	Name, Typed, Stored string
	Err                 error
}

// HitCases is the shared table of hit cases. The fake adapter, the local store
// and the external store all run it.
var HitCases = []HitCase{
	{Name: "exact", Typed: "Alpha", Stored: "Alpha"},
	{Name: "case and space ignored", Typed: "  gAMMA ", Stored: "Gamma"},
	{Name: "no such bullet", Typed: "Omega", Err: bulletfmt.ErrNotFound},
	{Name: "two bullets share the title", Typed: "DELTA", Err: bulletfmt.ErrMultiMatch},
}

// AddCase is one add that finds its title already stored: the typed title and
// the title the namespace holds, which Add reports as Stored.
type AddCase struct {
	Name, Typed, Stored string
}

// AddCases is the shared table of add cases, run over HitBullets by the fake
// adapter, the local store and the external store. A store keys its records by
// the stored title, so every one reports the stored case, never the typed one.
var AddCases = []AddCase{
	{Name: "exact", Typed: "Alpha", Stored: "Alpha"},
	{Name: "case ignored", Typed: "gamma", Stored: "Gamma"},
	{Name: "exact case variant wins", Typed: "delta", Stored: "delta"},
}
