package backlog

import "github.com/l4ci/rota/internal/blockedby"

// requireProof is the refusal for a done close without proof: nil when a row
// exists, else a RefusedError wrapping ErrProofMissing. MergePRGated instead
// collects unproven items so they can receive feedback together.
func requireProof(id string, count func() (int, error)) error {
	n, err := count()
	if err != nil {
		return err
	}
	if n <= 0 {
		return refused(blockedby.ProofMissing, ErrProofMissing,
			"[%s] no proof recorded, pass --no-proof to override", id)
	}
	return nil
}
