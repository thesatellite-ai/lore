package app

import (
	"context"
	"testing"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/op"
	opsdoctor "github.com/thesatellite-ai/lore/ops/doctor"
	hosthooks "github.com/thesatellite-ai/lore/wire/host"
)

// doctorSpecEntry is an op.Entry that only names its operation.
type doctorSpecEntry struct {
	op.Entry
	spec op.Spec
}

func (e doctorSpecEntry) Spec() op.Spec { return e.spec }

// TestDoctorContextRowsShareThePlainDoctorsSnapshot: a plain lore doctor
// runs with one read snapshot made before the operation, so its checks
// and the context rows read after it (LORE.md's budget, the private
// store) read and decode the project's rows once; a fixing doctor and
// every other command get none from this hook (bug hunt H-395,
// devco:D-1133: the context rows read and decoded every row of a
// 19-folder store again after the checks).
func TestDoctorContextRowsShareThePlainDoctorsSnapshot(t *testing.T) {
	hook := doctorRenderHook(&lateRender{}, t.TempDir(), t.TempDir())
	cases := []struct {
		name, opName, body string
		shared             bool
	}{
		{"plain doctor", opsdoctor.OpRun, `{}`, true},
		{"plain doctor, no body", opsdoctor.OpRun, ``, true},
		{"doctor --fix", opsdoctor.OpRun, `{"fix": true}`, false},
		{"another command", "task.list", `{}`, false},
	}
	for _, c := range cases {
		run := &hosthooks.Run{Entry: doctorSpecEntry{spec: op.Spec{Name: c.opName}}, Decoder: op.JSONDecoder{Body: []byte(c.body)}}
		ran, shared := false, false
		_, err := hook.Around(context.Background(), run, func(ctx context.Context) (op.Result, error) {
			ran = true
			shared = engine.EnsureReadSnapshot(ctx) == ctx // a ctx with a snapshot keeps it
			return op.Result{}, nil
		})
		if err != nil || !ran {
			t.Fatalf("%s: the operation did not run (%v)", c.name, err)
		}
		if shared != c.shared {
			t.Errorf("%s: the operation ran with a read snapshot made by the hook: %v, want %v", c.name, shared, c.shared)
		}
	}
}
