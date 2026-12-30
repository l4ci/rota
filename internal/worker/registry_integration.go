package worker

import (
	"encoding/json"
	"fmt"
	"github.com/l4ci/rota/internal/landing"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
)

// IntegrationBranch names the integration branch of a round.
func IntegrationBranch(round int, name string) string {
	return fmt.Sprintf("integration/r%d-%s", round, name)
}

// RecordIntegration writes it under its branch, replacing the earlier record
// but for what the CLI adds after a train released the integration lock: the
// PR and the interaction items stored since it was read are kept.
func RecordIntegration(root string, it landing.Integration) error {
	var ferr error
	err := Update(root, func(d *Doc) {
		m := integrationsOf(d.doc)
		if raw, ok := m.Get(it.Branch); ok {
			if old, err := decodeIntegration(raw); err == nil {
				if it.PR == "" {
					it.PR = old.PR
				}
				for _, id := range old.Items {
					if !slices.Contains(it.Items, id) {
						it.Items = append(it.Items, id)
					}
				}
			}
		}
		v, err := integrationValue(it)
		if err != nil {
			ferr = err
			return
		}
		m.Set(it.Branch, v)
		d.doc.Set("integrations", m)
	})
	if err != nil {
		return err
	}
	return ferr
}

// UpdateIntegration changes the record of branch under the registry lock; it
// is a no-op when the branch has no record.
func UpdateIntegration(root, branch string, mutate func(*landing.Integration)) error {
	var ferr error
	err := Update(root, func(d *Doc) {
		m := integrationsOf(d.doc)
		raw, ok := m.Get(branch)
		if !ok {
			return
		}
		it, err := decodeIntegration(raw)
		if err != nil {
			ferr = err
			return
		}
		mutate(&it)
		v, err := integrationValue(it)
		if err != nil {
			ferr = err
			return
		}
		m.Set(branch, v)
		d.doc.Set("integrations", m)
	})
	if err != nil {
		return err
	}
	return ferr
}

// SettleIntegration marks the post-landing cleanup of branch complete, so the
// next gate of its PR no longer replays it.
func SettleIntegration(root, branch string) error {
	return UpdateIntegration(root, branch, func(it *landing.Integration) { it.Settled = true })
}

// Integrations lists every recorded integration branch, in record order.
func (r Registry) Integrations() []landing.Integration {
	m := integrationsOf(r.doc)
	var out []landing.Integration
	for _, k := range m.Keys() {
		raw, _ := m.Get(k)
		if it, err := decodeIntegration(raw); err == nil {
			out = append(out, it)
		}
	}
	return out
}

// IntegrationByBranch is the record of an integration branch.
func (r Registry) IntegrationByBranch(branch string) (landing.Integration, bool) {
	return r.findIntegration(func(it landing.Integration) bool { return it.Branch == branch })
}

// IntegrationByPR is the integration whose PR is pr (compared by number).
func (r Registry) IntegrationByPR(pr string) (landing.Integration, bool) {
	if prNumText(pr) == "" {
		return landing.Integration{}, false
	}
	return r.findIntegration(func(it landing.Integration) bool { return it.PR != "" && prNumText(it.PR) == prNumText(pr) })
}

// IntegrationForItem is the open integration an interaction item was filed for.
func (r Registry) IntegrationForItem(id string) (landing.Integration, bool) {
	id = NormID(id)
	return r.findIntegration(func(it landing.Integration) bool {
		return !it.Landed && slices.ContainsFunc(it.Items, func(x string) bool { return NormID(x) == id })
	})
}

func (r Registry) findIntegration(match func(landing.Integration) bool) (landing.Integration, bool) {
	for _, it := range r.Integrations() {
		if match(it) {
			return it, true
		}
	}
	return landing.Integration{}, false
}

// integrationDecodeError is the first record Integrations skips, as the decode
// error UpdateIntegration would return for it: nil when every record decodes.
func (r Registry) integrationDecodeError() error {
	m := integrationsOf(r.doc)
	for _, k := range m.Keys() {
		raw, _ := m.Get(k)
		if _, err := decodeIntegration(raw); err != nil {
			return fmt.Errorf("integration record %s: %w", k, err)
		}
	}
	return nil
}

func integrationsOf(doc *jsonx.Object) *jsonx.Object { return objectMapOf(doc, "integrations") }

func integrationValue(it landing.Integration) (any, error) {
	b, err := json.Marshal(it)
	if err != nil {
		return nil, err
	}
	return jsonx.Decode(b)
}

func decodeIntegration(raw any) (landing.Integration, error) {
	var it landing.Integration
	b, err := jsonx.MarshalCompact(raw)
	if err != nil {
		return it, err
	}
	err = json.Unmarshal(b, &it)
	return it, err
}

// IntegrationPRBody is the body of the PR that lands an integration branch:
// its members, the required decision sections, and one line per member issue: a
// Closes line for a numbered one, so the merge ends it, and the bare key
// otherwise, since a key tracker reads no body and the gate closes it.
func IntegrationPRBody(it landing.Integration) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Integration branch `%s` of round %d: lands these reviewed PRs on `%s` together.\n\n", it.Branch, it.Round, it.Base)
	for _, m := range it.Members {
		fmt.Fprintf(&b, "- %s (%s)\n", m.PR, strutil.ShortSHA(m.Head))
	}
	b.WriteString("\nLand it with `rota worker gate`, never the merge button: the gate checks the fix commits' review and skips a second verify only when the base has not moved.\n\n")
	b.WriteString("## Assumptions\n\nNone of its own: each member PR and each interaction fix PR into the branch states its own.\n\n")
	fmt.Fprintf(&b, "## Rulings\n\nNone of its own: rota merged the members `--no-ff` and merged `%s` in; every other first-parent commit on the branch is a fix, reviewed before this PR lands.\n\n", it.Base)
	for _, m := range it.Members {
		if m.Issue == "" {
			continue
		}
		if key, ok := tracker.ParseKey(m.Issue); ok && key.Project() != "" {
			fmt.Fprintf(&b, "%s\n", key)
		} else {
			fmt.Fprintf(&b, "Closes #%s\n", strings.TrimPrefix(m.Issue, "#"))
		}
	}
	return b.String()
}
