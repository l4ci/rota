package worker

import (
	"reflect"
	"testing"

	"github.com/l4ci/rota/internal/postgate"
)

func TestLandingOptionTypesShared(t *testing.T) {
	for _, pair := range []struct {
		name             string
		worker, postgate reflect.Type
	}{
		{"gate", reflect.TypeFor[GateOpts](), reflect.TypeFor[postgate.GateOpts]()},
		{"train", reflect.TypeFor[TrainOpts](), reflect.TypeFor[postgate.TrainOpts]()},
	} {
		t.Run(pair.name, func(t *testing.T) {
			if pair.worker != pair.postgate {
				t.Fatalf("worker and postgate require different %s options: %v / %v", pair.name, pair.worker, pair.postgate)
			}
		})
	}
	if _, ok := any(Env{}).(postgate.Runner); !ok {
		t.Error("worker Env cannot execute postgate requests directly")
	}
}
