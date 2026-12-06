package harness

import (
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/hostenv"
)

// Every harness's account env name points a process at a real config dir. A
// sandbox or isolated test run must drop it, so a new harness cannot be missed
// (#4868). The name is read from AccountEnv, not restated here.
func TestAccountEnvNamesAreIsolated(t *testing.T) {
	for _, kind := range Kinds() {
		accts, ok := LookupAccounts(kind)
		if !ok {
			continue
		}
		entries := accts.AccountEnv(Account{ConfigDir: "/x", Home: "/x"})
		for _, entry := range entries {
			name, _, _ := strings.Cut(entry, "=")
			if !slices.Contains(hostenv.ConfigVars, name) {
				t.Errorf("%s: %s is not in hostenv.ConfigVars", kind, name)
			}
			if name != "CLAUDE_CONFIG_DIR" && !slices.Contains(hostenv.IsolationVars, name) {
				t.Errorf("%s: %s is not in hostenv.IsolationVars (isolate_env would keep it)", kind, name)
			}
		}
		if len(entries) == 0 {
			t.Errorf("%s: AccountEnv returned nothing for a configured account", kind)
		}
	}
}
