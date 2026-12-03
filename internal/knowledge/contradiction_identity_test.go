package knowledge

import (
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/fsio"
)

func TestPendingContradictionsFollowIdentityEdits(t *testing.T) {
	for _, tc := range []struct {
		name, topic, title, siblingTopic string
		edit                             func(Store) error
	}{
		{"topic rename", "New", "bullet", "New", func(s Store) error {
			_, err := s.RenameTopic(Umbrella, "Arch", "New", "")
			return err
		}},
		{"bullet move", "Destination", "bullet", "Arch", func(s Store) error {
			_, err := s.RenameTopic(Umbrella, "Arch", "Destination", " BuLLeT ")
			return err
		}},
		{"title replace", "Arch", "Renamed", "Arch", func(s Store) error {
			_, err := s.Replace(Umbrella, "Arch", "**bullet**", "**Renamed**")
			return err
		}},
		{"title case change", "Arch", "BULLET", "Arch", func(s Store) error {
			_, err := s.Replace(Umbrella, "Arch", "**bullet**", "**BULLET**")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := lockedStore(t)
			km, _ := s.KnowledgePath(Umbrella)
			if err := os.WriteFile(km, []byte("# K\n\n## Arch\n\n- **bullet** — disputed fact <!-- 2026-01-01 -->\n  continuation\n\n- **sibling** — other fact\n\nSurrounding prose.\n\n## Destination\n\nDestination prose.\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			s.Now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
			before := []Contradiction{
				{"Arch", " BuLLeT ", "first concern", "2026-01-02T03:04:05Z"},
				{"Elsewhere", "bullet", "unrelated", "2026-01-02T03:04:05Z"},
				{"Arch", "bullet", "second concern", "2026-01-02T03:04:05Z"},
				{"Arch", "sibling", "sibling concern", "2026-01-02T03:04:05Z"},
				{"Arch", "bullet", "second concern", "2026-01-02T03:04:05Z"},
			}
			for _, c := range before {
				if _, err := s.AddContradiction(c.Topic, c.Title, c.Text); err != nil {
					t.Fatal(err)
				}
			}
			// These hits must fold under the old identity before it moves.
			for range 2 {
				if _, err := s.Hit(Umbrella, "Arch", "bullet"); err != nil {
					t.Fatal(err)
				}
			}
			// An identity edit must retain loggedAt rather than restamp concerns.
			s.Now = func() time.Time { return time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC) }
			if err := tc.edit(s); err != nil {
				t.Fatal(err)
			}
			want := append([]Contradiction(nil), before...)
			for _, i := range []int{0, 2, 4} {
				want[i].Topic = tc.topic
				if tc.title != "bullet" {
					want[i].Title = tc.title
				}
			}
			want[3].Topic = tc.siblingTopic
			got, err := s.Contradictions()
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("queue after edit = %+v, %v; want %+v", got, err, want)
			}
			if has, err := s.HasContradiction(tc.topic, " "+tc.title+" "); err != nil || !has {
				t.Fatalf("new identity pending = %v, %v", has, err)
			}
			for range s.PromoteThreshold() {
				hit, err := s.Hit(Umbrella, tc.topic, tc.title)
				if err != nil || hit.Promoted || !hit.PromotionBlocked || hit.Entry.Tier != Provisional {
					t.Fatalf("pending concern no longer blocks promotion: %+v, %v", hit, err)
				}
			}
			if _, err := s.FoldHits(Umbrella); err != nil {
				t.Fatal(err)
			}
			entry, found, err := s.TierGet(Umbrella, tc.topic, tc.title)
			if err != nil || !found || entry.Hits != s.PromoteThreshold()+2 || entry.Tier != Provisional {
				t.Fatalf("edited owner lost tier/hits: %+v, %v, %v", entry, found, err)
			}
			if n, err := s.ClearContradiction(tc.topic, tc.title); err != nil || n != 3 {
				t.Fatalf("selective clear = %d, %v; want 3", n, err)
			}
			got, err = s.Contradictions()
			if err != nil || !reflect.DeepEqual(got, []Contradiction{want[1], want[3]}) {
				t.Fatalf("selective clear changed unrelated rows: %+v, %v", got, err)
			}
			if has, err := s.HasContradiction(tc.topic, tc.title); err != nil || has {
				t.Fatalf("cleared identity pending = %v, %v", has, err)
			}
			if hit, err := s.Hit(Umbrella, tc.topic, tc.title); err != nil || !hit.Promoted || hit.PromotionBlocked {
				t.Fatalf("explicit resolution did not unblock promotion: %+v, %v", hit, err)
			}
		})
	}
}

func TestIdentityEditKeepsConcurrentContradictionAppend(t *testing.T) {
	for _, tc := range []struct {
		name, topic, title string
		edit               func(Store) error
	}{
		{"topic rename", "New", "bullet", func(s Store) error {
			_, err := s.RenameTopic(Umbrella, "Arch", "New", "")
			return err
		}},
		{"bullet move", "Destination", "bullet", func(s Store) error {
			_, err := s.RenameTopic(Umbrella, "Arch", "Destination", "bullet")
			return err
		}},
		{"title replace", "Arch", "Renamed", func(s Store) error {
			_, err := s.Replace(Umbrella, "Arch", "**bullet**", "**Renamed**")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := lockedStore(t)
			writeBullets(t, s, "## Arch\n\n- **bullet** — disputed fact\n\n## Destination\n")
			s.Now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
			if _, err := s.AddContradiction("Arch", "bullet", "pending"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Hit(Umbrella, "Arch", "bullet"); err != nil {
				t.Fatal(err)
			}

			// Pause at the config boundary while the edit folds the old owner's
			// hit. If the queue is unlocked, finish the append before resuming;
			// otherwise let it wait for the edit. Both orders must keep the row.
			entered, release := make(chan struct{}), make(chan struct{})
			var pause, resume sync.Once
			unpause := func() { resume.Do(func() { close(release) }) }
			editStore := s
			editStore.Config = func(string) any {
				pause.Do(func() { close(entered); <-release })
				return nil
			}
			edited := make(chan error, 1)
			go func() { edited <- tc.edit(editStore) }()
			joined := false
			defer func() {
				unpause()
				if !joined {
					<-edited
				}
			}()
			select {
			case <-entered:
			case err := <-edited:
				joined = true
				t.Fatalf("edit ended before folding its buffered hit: %v", err)
			}
			unlock, available, err := fsio.TryLock(fsio.LockPath(s.queuePath()))
			if err != nil {
				t.Fatal(err)
			}
			appendRow := func() error {
				_, err := s.AddContradiction("Other", "concurrent", "keep me")
				return err
			}
			if available {
				unlock()
				if err := appendRow(); err != nil {
					t.Fatal(err)
				}
				unpause()
			} else {
				appended := make(chan error, 1)
				go func() { appended <- appendRow() }()
				unpause()
				if err := <-appended; err != nil {
					t.Fatal(err)
				}
			}
			err = <-edited
			joined = true
			if err != nil {
				t.Fatal(err)
			}
			want := []Contradiction{
				{tc.topic, tc.title, "pending", "2026-01-02T03:04:05Z"},
				{"Other", "concurrent", "keep me", "2026-01-02T03:04:05Z"},
			}
			got, err := s.Contradictions()
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("concurrent queue append lost or changed: %+v, %v; want %+v", got, err, want)
			}
		})
	}
}
