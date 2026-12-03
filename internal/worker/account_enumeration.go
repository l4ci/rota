package worker

import (
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/harness"
)

// enumerateAccounts keeps configured order, then adds named extras not already
// present by kind and name. The prefix before configured contains the harness
// entries (including ambient entries when requested); the suffix contains the
// first occurrence of each extra, with its original dir.
func enumerateAccounts(e Env, cfg any, home string, kinds []string, extra []config.Account, ambient bool) (list []config.Account, configured int) {
	seen := map[QuotaAccount]bool{}
	for _, kind := range kinds {
		if _, ok := harness.LookupQuotaReporter(kind); !ok {
			continue
		}
		hz, ok := harness.LookupAccounts(kind)
		if !ok {
			continue
		}
		entries := harness.AccountsFor(cfg, kind, home).Entries
		for _, entry := range entries {
			list = append(list, config.Account{Kind: kind, Name: entry.Name, Dir: entry.Dir})
			seen[QuotaAccount{kind, entry.Name}] = true
		}
		if ambient && len(entries) == 0 {
			list = append(list, config.Account{Kind: kind, Dir: hz.AmbientAccount(e.Getenv).Home})
			seen[QuotaAccount{kind, ""}] = true
		}
	}
	configured = len(list)
	for _, entry := range extra {
		ref := QuotaAccount{entry.Kind, entry.Name}
		if _, ok := harness.LookupQuotaReporter(entry.Kind); !ok || entry.Name == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		list = append(list, entry)
	}
	return list, configured
}
