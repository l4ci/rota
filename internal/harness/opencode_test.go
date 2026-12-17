package harness

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestOpenCodeLaunch(t *testing.T) {
	cases := []struct {
		cfg, model, want string
		refused          bool
	}{
		{``, "opencode-go/qwen3.8-flash", "opencode --model opencode-go/qwen3.8-flash", false},
		{``, "", "opencode", false},
		{`{"round":{"commands":{"opencode":"wrap opencode -m {model}"}}}`, "p/m", "wrap opencode -m p/m", false},
		{`{"round":{"commands":{"opencode":"wrap opencode -m {model}"}}}`, "", "", true},
		{`{"round":{"commands":{"opencode":"opencode --agent build"}}}`, "p/m", "opencode --agent build", false},
		{`{"round":{"commands":{"opencode":"opencode --agent build"}}}`, "", "opencode --agent build", false},
		{`{"round":{"commands":{"codex":"codex -x"}}}`, "", "opencode", false},
	}
	for _, c := range cases {
		got, err := (opencode{}).Launch(ConfigFor(cfgOf(t, c.cfg), OpenCode), c.model)
		if c.refused {
			if !usageRefusal(err) {
				t.Errorf("%s + %q: err = %v, want a usage refusal", c.cfg, c.model, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s + %q: %q, %v; want %q", c.cfg, c.model, got, err, c.want)
		}
	}
}

func TestOpenCodeModelApplies(t *testing.T) {
	for cfg, want := range map[string]bool{``: true, `{"round":{"commands":{"opencode":"opencode -x"}}}`: false, `{"round":{"commands":{"opencode":"opencode -m {model}"}}}`: true} {
		if got := (opencode{}).ModelApplies(ConfigFor(cfgOf(t, cfg), OpenCode)); got != want {
			t.Errorf("%s: %v want %v", cfg, got, want)
		}
	}
}

func TestOpenCodeResume(t *testing.T) {
	for cmd, want := range map[string]string{
		"opencode --model p/m":          "",
		"opencode -c":                   "-c",
		"opencode --continue":           "--continue",
		"opencode --model p/m -s ses_1": "-s",
		"opencode --session ses_1":      "--session",
		"opencode --fork":               "--fork",
		"opencode --session=ses_1":      "--session=ses_1",
		"opencode --session-other":      "",
	} {
		hit, err := (opencode{}).Resume(cmd)
		if err != nil || hit.Token != want {
			t.Errorf("%q: %q, %v; want %q", cmd, hit.Token, err, want)
		}
	}
}

func TestOpenCodeKinds(t *testing.T) {
	if !slices.Contains(Kinds(), OpenCode) || !Valid(OpenCode) {
		t.Fatalf("kinds = %v", Kinds())
	}
	h, ok := lookup(OpenCode)
	if !ok || h.Kind() != OpenCode {
		t.Fatalf("lookup(%q) = %v, %v", OpenCode, h, ok)
	}
	if h, ok := ForBinary("opencode"); !ok || h.Kind() != OpenCode {
		t.Errorf("ForBinary(opencode) = %v, %v", h, ok)
	}
	if h.WorkAccounts() || h.UsageMeter() || h.Tiers() != (TierRule{}) {
		t.Error("opencode: no round.accounts, no usage meter, optional tier map")
	}
	for cfg, want := range map[string]bool{
		``:                                     false,
		`{"round":{"harnesses":["opencode"]}}`: true,
		`{"round":{"tiers":{"opencode":{"light":"p/m"}}}}`:                   true,
		`{"round":{"commands":{"opencode":"opencode"}}}`:                     true,
		`{"round":{"accounts":[{"kind":"opencode","name":"a","dir":"/x"}]}}`: true,
	} {
		if got := h.Configured(ConfigFor(cfgOf(t, cfg), OpenCode)); got != want {
			t.Errorf("Configured(%s) = %v, want %v", cfg, got, want)
		}
	}
	l := h.Accounts(ConfigFor(cfgOf(t, `{"round":{"accounts":[{"kind":"claude","name":"c","dir":"/c"},{"kind":"opencode","name":"a","dir":"/x"}]}}`), OpenCode))
	if l.Key != "round.accounts" || len(l.Entries) != 1 || l.Entries[0] != (AccountEntry{Name: "a", Dir: "/x"}) {
		t.Errorf("Accounts = %+v", l)
	}
}

// opencodeProbe answers the opencode and herdr calls a preflight makes.
type opencodeProbe struct {
	help     string
	models   string
	modelsRC int
	modelsEr error
	stale    bool  // herdr reports the opencode integration not current
	herdrErr error // `herdr integration status` cannot run
	calls    []string
}

func (o *opencodeProbe) probe() Probe {
	return Probe{
		Look: func(n string) (string, bool) { return "/bin/" + n, true },
		Run: func(_ context.Context, bin string, args, env []string) (Result, error) {
			call := strings.TrimPrefix(bin, "/bin/") + " " + strings.Join(args, " ")
			o.calls = append(o.calls, call+" | "+strings.Join(env, " "))
			switch call {
			case "opencode --version":
				return Result{Stdout: "1.17.9\n"}, nil
			case "opencode --help":
				return Result{Stdout: o.help}, nil
			case "opencode models":
				return Result{Stdout: o.models, ExitCode: o.modelsRC}, o.modelsEr
			case "herdr integration status":
				if o.herdrErr != nil {
					return Result{}, o.herdrErr
				}
				if o.stale {
					return Result{Stdout: "opencode: not installed (/x)\n"}, nil
				}
				return Result{Stdout: "opencode: current (v13) (/x)\n"}, nil
			}
			return Result{}, nil
		},
	}
}

const opencodeHelp = "  -m, --model   model to use\n      --prompt  prompt to use\n"

func opencodePreflight(t *testing.T, o *opencodeProbe, po PreflightOpts) (Setup, error) {
	t.Helper()
	cd := t.TempDir()
	po.Host.OpenCodeHost = true // These probes exercise a supported host.
	po.Slot, po.CommonDir = "ben", func() (string, error) { return cd, nil }
	return (opencode{}).Preflight(context.Background(), o.probe(), po)
}

func TestOpenCodePreflight(t *testing.T) {
	refusal := func(err error) *Refusal {
		r, _ := err.(*Refusal)
		return r
	}
	// The flags of the launch line must be in `opencode --help`; the version
	// is shown, never compared.
	o := &opencodeProbe{help: opencodeHelp}
	set, err := opencodePreflight(t, o, PreflightOpts{Launch: "opencode --model p/m --prompt"})
	if err != nil || set.Version != "1.17.9" || !strings.HasSuffix(set.StateDir, "/rota/opencode/ben") {
		t.Fatalf("%+v %v", set, err)
	}
	if !slices.ContainsFunc(o.calls, func(c string) bool { return strings.HasPrefix(c, "opencode --help") }) {
		t.Errorf("the launch flags are probed through --help: %v", o.calls)
	}
	_, err = opencodePreflight(t, &opencodeProbe{help: opencodeHelp}, PreflightOpts{Launch: "opencode --model p/m --new-flag --other-flag"})
	const wantFlags = "opencode --help does not list --new-flag, --other-flag, which the launch line uses; update opencode or change round.commands.opencode"
	if r := refusal(err); r == nil || r.Class != Refused || r.BlockedBy != BlockOpencodeFlags || r.Msg != wantFlags || r.Hint != "" {
		t.Errorf("a launch flag --help does not list is refused as %q: %v", BlockOpencodeFlags, err)
	}
}

func TestOpenCodePreflightWarnsOnAModelItDoesNotList(t *testing.T) {
	launch := "opencode --model opencode-go/qwen3.6-plus"
	for name, c := range map[string]struct {
		o    opencodeProbe
		warn bool
	}{
		"unlisted":   {opencodeProbe{models: "opencode-go/qwen3.8-flash\nopencode-go/minimax-m3\n"}, true},
		"listed":     {opencodeProbe{models: "opencode-go/qwen3.6-plus\n"}, false},
		"offline":    {opencodeProbe{modelsRC: 1}, false},
		"empty list": {opencodeProbe{}, false},
		"cannot run": {opencodeProbe{modelsEr: errors.New("timeout")}, false},
	} {
		o := c.o
		o.help = opencodeHelp
		set, err := opencodePreflight(t, &o, PreflightOpts{Launch: launch})
		if err != nil {
			t.Errorf("%s: a model list never refuses: %v", name, err)
		}
		if got := len(set.Warnings) > 0; got != c.warn {
			t.Errorf("%s: warnings = %v", name, set.Warnings)
		}
	}
	// No tier model, no `opencode models` call.
	o := &opencodeProbe{help: opencodeHelp}
	if _, err := opencodePreflight(t, o, PreflightOpts{Launch: "opencode"}); err != nil || strings.Contains(strings.Join(o.calls, "\n"), "opencode models") {
		t.Errorf("%v %v", err, o.calls)
	}
}

func TestOpenCodePreflightAccountAndHerdr(t *testing.T) {
	o := &opencodeProbe{help: opencodeHelp, stale: true}
	set, err := opencodePreflight(t, o, PreflightOpts{
		Launch: "opencode", Host: HostTraits{HerdrIntegration: true},
		Accounts: []HomeAccount{{Name: "a", Home: "/cfg/a"}, {Name: "b", Home: "/cfg/b"}},
		Load:     map[string]int{"a": 2},
	})
	if err != nil || set.Account != "b" || set.Home != "/cfg/b" {
		t.Fatalf("the least loaded account: %+v %v", set, err)
	}
	if len(set.Warnings) != 1 || !strings.Contains(set.Warnings[0], "herdr integration install opencode") {
		t.Errorf("a stale herdr integration warns: %v", set.Warnings)
	}
	if !strings.Contains(strings.Join(o.calls, "\n"), "opencode --version | OPENCODE_CONFIG_DIR=/cfg/b") {
		t.Errorf("probes run under the account's config dir: %v", o.calls)
	}
	_, err = opencodePreflight(t, &opencodeProbe{help: opencodeHelp}, PreflightOpts{Launch: "opencode", Accounts: []HomeAccount{{Name: "a"}}})
	if !usageRefusal(err) {
		t.Errorf("an account without a configDir is a usage error: %v", err)
	}
	// tmux needs no herdr: no integration call.
	o = &opencodeProbe{help: opencodeHelp, stale: true}
	if set, err := opencodePreflight(t, o, PreflightOpts{Launch: "opencode"}); err != nil || len(set.Warnings) != 0 || strings.Contains(strings.Join(o.calls, "\n"), "herdr") {
		t.Errorf("%+v %v %v", set, err, o.calls)
	}
}

func TestOpenCodeDoctorPlan(t *testing.T) {
	d := (opencode{}).Doctor()
	if d.Check != "opencode" || d.Binary != "opencode" || !d.Unguarded || d.Runnable == nil || d.Home == nil {
		t.Fatalf("%+v", d)
	}
	o := &opencodeProbe{help: opencodeHelp}
	if v, ok := d.Runnable(context.Background(), o.probe(), "/bin/opencode", ""); !ok || v != "1.17.9" {
		t.Errorf("Runnable = %q %v", v, ok)
	}
	if got := d.Home(context.Background(), o.probe(), "/bin/opencode", "", Home{}); got != nil {
		t.Errorf("without herdr there is nothing to check: %v", got)
	}
}

// opencodeVersion shows the first line of `--version` output; strutil splits
// on any line break, so a CRLF ending leaves no stray \r.
func TestOpencodeVersionFirstLine(t *testing.T) {
	for name, out := range map[string]string{
		"lf": "1.17.9\nextra\n", "crlf": "1.17.9\r\nextra\r\n", "leading blank": "\r\n1.17.9\r\n",
	} {
		p := Probe{Run: func(context.Context, string, []string, []string) (Result, error) { return Result{Stdout: out}, nil }}
		if v, ok := opencodeVersion(context.Background(), p, "opencode", t.TempDir()); !ok || v != "1.17.9" {
			t.Errorf("%s: version = %q, %v; want 1.17.9", name, v, ok)
		}
	}
}

// An unrunnable herdr is one policy for both adapters: codex refuses, opencode
// warns because its integration only sharpens state. Neither passes silently.
func TestOpenCodePreflightWarnsWhenHerdrCannotRun(t *testing.T) {
	o := &opencodeProbe{help: opencodeHelp, herdrErr: errors.New("permission denied")}
	set, err := opencodePreflight(t, o, PreflightOpts{Launch: "opencode", Host: HostTraits{HerdrIntegration: true}})
	if err != nil {
		t.Fatalf("an unrunnable herdr warns, never refuses: %v", err)
	}
	if len(set.Warnings) != 1 || !strings.Contains(set.Warnings[0], "herdr integration status could not run") || !strings.Contains(set.Warnings[0], "permission denied") {
		t.Errorf("an unrunnable herdr must surface as a warning: %v", set.Warnings)
	}
}
