package round

import (
	"time"

	"github.com/l4ci/rota/internal/worker"
)

// wire rebuilds the round and worker dependencies from the fixture's worker env.
func (f *moveFx) wire(mod func(*worker.Env)) {
	mod(&f.ws)
	f.env = f.env.WithWorkerEnv(f.ws)
}

func withNow(e *Env, now func() time.Time)          { e.Now = now }
func withGetenv(e *Env, getenv func(string) string) { e.Getenv = getenv }
func withConfig(e *Env, config func(string) any)    { e.Config = config }
