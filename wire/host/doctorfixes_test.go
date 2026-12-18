package host

import (
	"testing"

	"github.com/spf13/cobra"

	"github.com/thesatellite-ai/lore/op"
	opsdoctor "github.com/thesatellite-ai/lore/ops/doctor"
)

// TestDoctorFixes: lore doctor --fix is told apart from a plain doctor by
// its CLI flag or its REST body, and no other command is a fixing doctor
// (bug hunt H-395, devco:D-1133: doctor's context hook shares a plain
// doctor's read snapshot and asks the same question as the wiring mode).
func TestDoctorFixes(t *testing.T) {
	doctor := specEntry{spec: op.Spec{Name: opsdoctor.OpRun}}
	flagCmd := func(set bool) *cobra.Command {
		c := &cobra.Command{Use: "doctor"}
		c.Flags().Bool(doctorFixFlag, false, "")
		if set {
			if err := c.Flags().Set(doctorFixFlag, "true"); err != nil {
				t.Fatal(err)
			}
		}
		return c
	}
	cases := []struct {
		name string
		run  Run
		want bool
	}{
		{"cli --fix", Run{Entry: doctor, Cmd: flagCmd(true)}, true},
		{"cli plain", Run{Entry: doctor, Cmd: flagCmd(false)}, false},
		{"rest fix", Run{Entry: doctor, Decoder: op.JSONDecoder{Body: []byte(`{"fix": true}`)}}, true},
		{"rest plain", Run{Entry: doctor, Decoder: op.JSONDecoder{Body: []byte(`{}`)}}, false},
		{"rest unreadable", Run{Entry: doctor, Decoder: op.JSONDecoder{Body: []byte(`{"fix":`)}}, false},
		{"no body", Run{Entry: doctor}, false},
		{"another op with fix in its body", Run{Entry: specEntry{spec: op.Spec{Name: "task.list"}}, Decoder: op.JSONDecoder{Body: []byte(`{"fix": true}`)}}, false},
	}
	for _, c := range cases {
		if got := DoctorFixes(&c.run); got != c.want {
			t.Errorf("%s: DoctorFixes = %v, want %v", c.name, got, c.want)
		}
	}
}
