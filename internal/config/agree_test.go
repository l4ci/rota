package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// readerOpenEnums are the enum keys whose readers accept more than their listed
// choices, stated here from the readers rather than from the code under test.
var readerOpenEnums = map[string]bool{"work.isolation": true, "work.mergeStrategy": true, RoundDispatchKey: true, "qa.gate": true}

func TestSetEnumStrictnessFollowsReaders(t *testing.T) {
	for _, key := range Keys {
		if key.Type != TypeEnum || key.Name == ReviewKey {
			continue
		}
		root := project(t, "", "")
		_, err := Set(root, key.Name, "not-a-choice")
		if readerOpenEnums[key.Name] {
			if err != nil {
				t.Errorf("%s is an open enum, set refused: %v", key.Name, err)
			}
			continue
		}
		bad := []string{"not-a-choice", "7"}
		if key.Default != "" {
			bad = append(bad, "")
		}
		for _, v := range bad {
			if _, err := Set(root, key.Name, v); !errors.Is(err, ErrBadValue) {
				t.Errorf("%s=%q: err = %v, want ErrBadValue", key.Name, v, err)
			}
		}
		if _, statErr := os.Stat(filepath.Join(root, ".rota", "config.json")); statErr == nil {
			t.Errorf("%s: a refused set must write nothing", key.Name)
		}
		for _, c := range key.Choices {
			if err := Validate(key.Name, c); err != nil {
				t.Errorf("%s=%s is a choice but Validate refuses: %v", key.Name, c, err)
			}
		}
		if key.Default == "" {
			if err := Validate(key.Name, ""); err != nil {
				t.Errorf("%s: empty clears an enum with an empty default: %v", key.Name, err)
			}
		}
	}
}

func TestEscalateIssueSetAndCheckAgree(t *testing.T) {
	for _, good := range []string{"PROJ-123", "proj-12", "#42", "42", "0", "ENG-1"} {
		if err := Validate("orchestrator.escalateIssue", good); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	for _, bad := range []string{"-1", "not a key", "PROJ-", "12-34"} {
		err := Validate("orchestrator.escalateIssue", bad)
		if !errors.Is(err, ErrBadValue) {
			t.Errorf("%q: err = %v, want ErrBadValue", bad, err)
		}
	}
	root, env := layerRig(t, `{}`, `{"orchestrator":{"escalateIssue":"PROJ-12"}}`, `{}`)
	if got := TypeProblems(env, root); len(got) != 0 {
		t.Errorf("config check reports %v for a key the reader accepts", got)
	}
	if _, err := Set(project(t, "", ""), "orchestrator.escalateIssue", "PROJ-123"); err != nil {
		t.Errorf("set PROJ-123: %v", err)
	}
}

func TestSetGlobalRefusesIneligibleKeys(t *testing.T) {
	for _, tc := range []struct {
		key     string
		want    error
		message string
	}{
		{RoundRoleKey, ErrLocalOnly, `machine-local key, not a global one "round.role": the global layer merges into every project, so a support role would fence them all; set it in .rota/config.local.json`},
		{"git.baseBranch", ErrProjectOwned, `project-owned key, not a global one "git.baseBranch"`},
	} {
		t.Run(tc.key, func(t *testing.T) {
			dir := t.TempDir()
			_, err := SetGlobal(dir, tc.key, "support")
			if !errors.Is(err, tc.want) || err.Error() != tc.message {
				t.Fatalf("err = %v, want %s", err, tc.message)
			}
			if _, statErr := os.Stat(GlobalPath(dir)); !os.IsNotExist(statErr) {
				t.Errorf("a refused global set must write nothing: %v", statErr)
			}
		})
	}
}

// TestCheckAgreesWithSetPerKey drives one value per key through both seams:
// config set refuses it, so config check must report it too.
func TestCheckAgreesWithSetPerKey(t *testing.T) {
	for _, tc := range []struct{ key, json, doc string }{
		{"orchestrator.escalateIssue", `"not a key"`, `{"orchestrator":{"escalateIssue":"not a key"}}`},
		{"issues.source", `"githb"`, `{"issues":{"source":"githb"}}`},
		{"round.slots", "0", `{"round":{"slots":0}}`},
		{"round.roster", `"nope"`, `{"round":{"roster":"nope"}}`},
		{"round.support", `"main"`, `{"round":{"support":"main"}}`},
		{"git.remote", `"bad remote"`, `{"git":{"remote":"bad remote"}}`},
		{"ship.mergeApprovalPaths", `[""]`, `{"ship":{"mergeApprovalPaths":[""]}}`},
		{"round.sharedPaths", `[""]`, `{"round":{"sharedPaths":[""]}}`},
		{"round.commands.claude", `7`, `{"round":{"commands":{"claude":7}}}`},
	} {
		t.Run(tc.key, func(t *testing.T) {
			if err := Validate(tc.key, tc.json); !errors.Is(err, ErrBadValue) {
				t.Fatalf("set precondition: Validate err = %v, want ErrBadValue", err)
			}
			root, env := layerRig(t, `{}`, tc.doc, `{}`)
			problems := strings.Join(TypeProblems(env, root), "\n")
			if !strings.Contains(problems, tc.key) {
				t.Errorf("config check problems %q do not name %s", problems, tc.key)
			}
		})
	}
}
