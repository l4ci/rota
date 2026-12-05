package tracker

import "testing"

// A key-based tracker that implemented PushTrust would let the callers that
// pass Comment.Author to a trust check be fooled by a shared display name.
func TestKeyBasedTrackersAreNotPushTrust(t *testing.T) {
	for name, tr := range map[string]any{"jira": &Jira{}, "linear": &Linear{}, "itsaplan": &Itsaplan{}} {
		if _, ok := tr.(PushTrust); ok {
			t.Errorf("%s implements PushTrust: audit every Comment.Author trust check for AuthorID first (#4845)", name)
		}
		if _, ok := tr.(IssueTrust); ok {
			t.Errorf("%s implements IssueTrust", name)
		}
	}
}
