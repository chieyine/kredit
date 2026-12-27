package main

import (
	"os/exec"
	"strings"
	"testing"
)

func TestConfigCheckFailsClosedWithoutLaunchEvidence(t *testing.T) {
	command := exec.Command("go", "run", ".")
	command.Env = append(command.Environ(), "APP_ENV=production", "LEGAL_APPROVAL_REFERENCE=", "SESSION_SIGNING_KEY=")
	output, err := command.CombinedOutput()
	if err == nil {
		t.Fatal("expected incomplete production configuration to fail")
	}
	if !strings.Contains(string(output), "production configuration rejected") {
		t.Fatalf("unexpected output: %s", output)
	}
	for name, test := range map[string]struct {
		args []string
		want string
	}{
		"misspelled option":   {[]string{"stored"}, "unexpected argument"},
		"missing environment": {nil, "not production"},
	} {
		command = exec.Command("go", append([]string{"run", "."}, test.args...)...)
		command.Env = append(command.Environ(), "APP_ENV=")
		if output, err = command.CombinedOutput(); err == nil || !strings.Contains(string(output), test.want) {
			t.Errorf("%s: %v %s", name, err, output)
		}
	}
}
