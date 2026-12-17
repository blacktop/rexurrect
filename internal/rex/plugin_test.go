package rex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/blacktop/rexurrect/internal/receipt"
)

func TestPluginMetadata(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "plugins", "rexurrect")
	read := func(path string, value any) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, value); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	var codex struct {
		Name       string `json:"name"`
		Version    string `json:"version"`
		Skills     string `json:"skills"`
		Hooks      string `json:"hooks"`
		Extensions struct {
			OpenAI struct {
				OnboardingSkill string `json:"onboardingSkill"`
			} `json:"com.openai"`
		} `json:"extensions"`
	}
	read(filepath.Join(root, ".codex-plugin", "plugin.json"), &codex)
	if codex.Name != "rexurrect" || codex.Version == "" ||
		codex.Skills != "./skills/" || codex.Hooks != "./hooks/codex.json" ||
		codex.Extensions.OpenAI.OnboardingSkill != "./skills/setup/SKILL.md" {
		t.Fatalf("invalid Codex plugin identity or hook selection: %+v", codex)
	}
	if _, err := os.Lstat(filepath.Join(root, "plugin.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("root Agent Plugins manifest would suppress hooks in Codex 0.163.0: %v", err)
	}
	var claude struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Hooks   string `json:"hooks"`
	}
	read(filepath.Join(root, ".claude-plugin", "plugin.json"), &claude)
	if claude.Name != codex.Name || claude.Version != codex.Version || claude.Hooks != "./hooks/claude.json" {
		t.Fatalf("Claude manifest differs from Codex package: %+v", claude)
	}
	var agy struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	read(filepath.Join(root, ".antigravity-plugin", "plugin.json"), &agy)
	if agy.Name != codex.Name || agy.Version != codex.Version {
		t.Fatalf("Antigravity manifest differs from Codex package: %+v", agy)
	}
	// agy loads a native plugin's hooks only from hooks.json at its root.
	for _, hooks := range []string{codex.Hooks, claude.Hooks, "./hooks.json"} {
		if _, err := os.Stat(filepath.Join(root, strings.TrimPrefix(hooks, "./"))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(filepath.Join(root, "hooks", "hooks.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("default hooks file would bypass host-specific selection: %v", err)
	}
	for _, skill := range []string{"setup", "status"} {
		if _, err := os.Stat(filepath.Join(root, "skills", skill, "SKILL.md")); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range append([]string{"rexurrect.sh"}, fishEntries()...) {
		if _, err := os.Stat(filepath.Join(root, "shell", entry)); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Stat(filepath.Join(root, "shell", "rexurrect-launch")); err != nil || info.Mode().Perm()&0111 == 0 {
		t.Fatalf("rexurrect-launch must be an executable script: %v %v", info, err)
	}
	var claudeMarket struct {
		Name    string `json:"name"`
		Plugins []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"plugins"`
	}
	read(filepath.Join("..", "..", ".claude-plugin", "marketplace.json"), &claudeMarket)
	if claudeMarket.Name != "rexurrect" || len(claudeMarket.Plugins) != 1 ||
		claudeMarket.Plugins[0].Name != codex.Name ||
		claudeMarket.Plugins[0].Source != "./plugins/rexurrect" {
		t.Fatalf("shared marketplace does not resolve the package: %+v", claudeMarket)
	}
}

type pluginHookCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

type pluginHookGroup struct {
	Matcher string              `json:"matcher"`
	Hooks   []pluginHookCommand `json:"hooks"`
}

func decodePluginHooks(t *testing.T, data []byte) map[string][]pluginHookGroup {
	t.Helper()
	var config struct {
		Hooks map[string][]pluginHookGroup `json:"hooks"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	return config.Hooks
}

// hookFixture is a copy of the plugin, the receipt CLI built from this
// checkout, and a scripted Rex whose second session holds the pane's block,
// the block of paneEnv and agentReceipt(1, "").
type hookFixture struct {
	client          Client
	root, pack, dir string
	// env is the hook environment of a pane: HOME is root and PATH finds the
	// CLI, the scripted rex and jq.
	env []string
}

// runHook runs a hook command the way its host does: through sh under the
// handler's timeout, in dir, with the pane environment plus env. It returns
// the command's stdout.
func (f hookFixture) runHook(t *testing.T, command pluginHookCommand, dir string, payload []byte, env ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Duration(command.Timeout)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command.Command)
	cmd.Dir = dir
	cmd.Env = append(slices.Clone(f.env), env...)
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("%w: %s%s", err, stdout.Bytes(), stderr.Bytes())
	}
	return stdout.String(), nil
}

func (f hookFixture) receiptFile(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "receipts.json"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func (f hookFixture) assertReceipts(t *testing.T, want ...receipt.Receipt) {
	t.Helper()
	got, err := f.client.ListReceipts(t.Context(), f.dir)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("receipts: %+v, want %+v: %v", got, want, err)
	}
}

func newHookFixture(t *testing.T) hookFixture {
	t.Helper()
	r := agentReceipt(1, "")
	root := t.TempDir()
	pack := filepath.Join(root, "plugin with spaces")
	if err := os.CopyFS(pack, os.DirFS("../../plugins/rexurrect")); err != nil {
		t.Fatal(err)
	}
	// The pane names only its block, so registration has to find the session
	// holding it; the first listed session holds none.
	c := scriptClient(t, `
case "$6:$8" in
  whoami:*) printf '%s\n' '{"host_id":"host","instance_id":"instance","rex_version":"version"}' ;;
  api:server.version) printf '%s\n' '{"rex_version":"version","commit":"commit"}' ;;
  api:session.list) printf '%s\n' '{"sessions":[{"session_id":"session:01234567-89ab-4cde-8fab-00000000ffff"},{"session_id":"`+r.SessionID+`"}]}' ;;
  api:session.list_blocks)
    case "$9" in
      *'"`+r.SessionID+`"'*) printf '%s\n' '{"blocks":[{"block_id":"`+r.BlockID+`","flavor":"com.superlogical.terminal.shell"}]}' ;;
      *) printf '%s\n' '{"blocks":[]}' ;;
    esac ;;
  *) exit 1 ;;
esac
`)
	bin, dir := filepath.Join(root, "bin"), filepath.Join(root, "saved")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	buildReceiptCLI(t, bin)
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"rex": c.Binary, "jq": jq} {
		if err := os.Symlink(target, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	env := append(paneEnv(root, bin, "unix://"+c.Socket, dir), "CLAUDE_PLUGIN_ROOT="+pack, "PLUGIN_ROOT="+pack)
	return hookFixture{client: c, root: root, pack: pack, dir: dir, env: env}
}

func TestPluginReceiptHooks(t *testing.T) {
	t.Parallel()
	r := commandReceipt(1, "codex", "codex")
	r.Effort = ""
	f := newHookFixture(t)
	configs := make(map[string]map[string][]pluginHookGroup)
	for _, host := range []string{"codex", "claude"} {
		data, err := os.ReadFile(filepath.Join(f.pack, "hooks", host+".json"))
		if err != nil {
			t.Fatal(err)
		}
		configs[host] = decodePluginHooks(t, data)
	}
	doc, err := os.ReadFile("../../docs/compatibility.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(doc), "#### Codex lifecycle hook\n")
	_, rest, start := strings.Cut(section, "```json\n")
	manual, _, end := strings.Cut(rest, "\n```")
	if !found || !start || !end {
		t.Fatal("documented Codex hook configuration not found")
	}
	configs["manual-codex"] = decodePluginHooks(t, []byte(manual))
	commands := make(map[string]map[string]pluginHookCommand)
	for host, config := range configs {
		commands[host] = make(map[string]pluginHookCommand)
		for _, event := range []string{"SessionStart", "SessionEnd"} {
			groups := config[event]
			if len(groups) != 1 || len(groups[0].Hooks) != 1 {
				t.Fatalf("unexpected %s %s configuration", host, event)
			}
			command := groups[0].Hooks[0]
			slowCodexExit := host != "claude" && event == "SessionEnd" && command.Timeout > 3
			if command.Type != "command" || command.Timeout <= 0 || command.Timeout > 60 || slowCodexExit {
				t.Fatalf("invalid %s %s handler: %+v", host, event, command)
			}
			commands[host][event] = command
		}
		matcher, err := regexp.Compile(config["SessionStart"][0].Matcher)
		if err != nil {
			t.Fatal(err)
		}
		for _, source := range []string{"startup", "resume", "clear", "fork", "compact", "unknown"} {
			want := source != "unknown" && (source != "compact" || host == "claude")
			if matcher.MatchString(source) != want {
				t.Fatalf("%s matcher for %s does not match the supported sources", host, source)
			}
		}
	}

	manualHookDir := filepath.Join(f.root, ".agents", "hooks")
	if err := os.MkdirAll(manualHookDir, 0700); err != nil {
		t.Fatal(err)
	}
	hook, err := os.ReadFile(filepath.Join(f.pack, "scripts", "receipt-hook.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(manualHookDir, "rexurrect-codex.sh"), hook, 0600); err != nil {
		t.Fatal(err)
	}
	runPayload := func(t *testing.T, host, owner string, payload map[string]string, extra ...string) error {
		t.Helper()
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		event := payload["hook_event_name"]
		markers := []string{"RR_HARNESS=" + owner, "RR_HOST=" + strings.TrimPrefix(host, "manual-")}
		if _, err := f.runHook(t, commands[host][event], "", data, append(markers, extra...)...); err != nil {
			return fmt.Errorf("%s %s: %w", host, event, err)
		}
		return nil
	}
	run := func(t *testing.T, host, owner, event, source, id string, extra ...string) error {
		t.Helper()
		payload := map[string]string{"hook_event_name": event, "session_id": id}
		if event == "SessionStart" {
			payload["source"], payload["model"] = source, r.Model
		}
		return runPayload(t, host, owner, payload, extra...)
	}
	for _, tc := range []struct {
		host, harness, source string
		extra                 []string
	}{
		{"codex", "codex", "startup", nil},
		{"codex", "codex", "resume", nil},
		{"codex", "codex", "clear", nil},
		{"codex", "codex", "fork", nil},
		{"manual-codex", "codex", "startup", nil},
		{"manual-codex", "codex", "compact", nil},
		{"claude", "claude", "startup", []string{"CLAUDECODE=1", "RR_EFFORT=high"}},
		{"claude", "claude", "resume", []string{"CLAUDECODE=1", "RR_EFFORT=high"}},
		{"claude", "claude", "clear", []string{"CLAUDECODE=1", "RR_EFFORT=high"}},
		{"claude", "claude", "compact", []string{"CLAUDECODE=1", "RR_EFFORT=high"}},
		{"claude", "claude", "fork", []string{"CLAUDECODE=1", "RR_EFFORT=high"}},
	} {
		t.Run(tc.host+"/"+tc.harness+"/"+tc.source, func(t *testing.T) {
			if err := run(t, tc.host, tc.harness, "SessionStart", tc.source, r.Conversation, tc.extra...); err != nil {
				t.Fatal(err)
			}
			want := r
			want.Host, want.Command = strings.TrimPrefix(tc.host, "manual-"), tc.harness
			if tc.host == "claude" {
				want.Effort = "high"
			}
			f.assertReceipts(t, want)
			if tc.source == "startup" {
				if err := run(t, tc.host, tc.harness, "SessionEnd", "", agentReceipt(2, "codex").Conversation, tc.extra...); err != nil {
					t.Fatal(err)
				}
				f.assertReceipts(t, want)
			}
			if err := run(t, tc.host, tc.harness, "SessionEnd", "", r.Conversation, tc.extra...); err != nil {
				t.Fatal(err)
			}
			f.assertReceipts(t)
		})
	}

	outer := commandReceipt(3, "codex", "codex")
	outer.Key = r.Key
	if err := f.client.SetReceipt(t.Context(), f.dir, outer); err != nil {
		t.Fatal(err)
	}
	before := f.receiptFile(t)
	if err := run(t, "claude", "claude", "SessionEnd", "", outer.Conversation, "CLAUDECODE=1"); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, f.receiptFile(t)) {
		t.Fatal("wrong harness cleared the enclosing receipt")
	}
	for _, tc := range []struct {
		name, host, owner, event, source string
		extra                            []string
		wantErr                          bool
	}{
		{"missing-owner", "codex", "", "SessionStart", "startup", nil, false},
		{"missing-host", "codex", "codex", "SessionStart", "startup", []string{"RR_HOST="}, false},
		{"foreign-host", "codex", "codex", "SessionStart", "startup", []string{"RR_HOST=claude"}, false},
		{"claude-marker-under-codex", "claude", "claude", "SessionStart", "startup", []string{"RR_HOST=codex"}, false},
		{"nested-claude", "codex", "codex", "SessionStart", "startup", []string{"CLAUDECODE=1"}, false},
		{"nested-codex", "codex", "codex", "SessionStart", "startup", []string{"CODEX_THREAD_ID=outer"}, false},
		{"claude-under-codex", "claude", "claude", "SessionStart", "startup", []string{"CODEX_THREAD_ID=outer"}, false},
		{"claude-under-agy", "claude", "claude", "SessionStart", "startup", []string{"ANTIGRAVITY_CONVERSATION_ID=outer"}, false},
		{"nested-end", "codex", "codex", "SessionEnd", "", []string{"CODEX_THREAD_ID=outer"}, false},
		{"unknown-source", "claude", "claude", "SessionStart", "unknown", nil, false},
		{"missing-block", "codex", "codex", "SessionStart", "startup", []string{"REX_BLOCK="}, false},
		{"oversized-input", "codex", "codex", "SessionStart", strings.Repeat("x", 65537), nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := run(t, tc.host, tc.owner, tc.event, tc.source, r.Conversation, tc.extra...)
			if (err != nil) != tc.wantErr {
				t.Fatalf("hook error = %v, want error %t", err, tc.wantErr)
			}
			if !bytes.Equal(before, f.receiptFile(t)) {
				t.Fatal("skipped hook changed the enclosing receipt")
			}
		})
	}
	if err := runPayload(t, "claude", "claude", map[string]string{
		"hook_event_name": "SessionStart", "session_id": r.Conversation,
		"source": "startup", "model": r.Model, "agent_id": "child-agent",
	}, "CLAUDECODE=1"); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, f.receiptFile(t)) {
		t.Fatal("Claude subagent hook changed the enclosing receipt")
	}

	envFile := filepath.Join(f.root, "claude-tool-environment")
	const existing = "export KEEP_EXISTING='yes'\n"
	if err := os.WriteFile(envFile, []byte(existing), 0600); err != nil {
		t.Fatal(err)
	}
	const marker = "export RR_HARNESS='' RR_HOST=''\n"
	if err := run(t, "claude", "claude", "SessionStart", "resume", outer.Conversation,
		"CLAUDECODE=1", "RR_EFFORT=high", "CLAUDE_ENV_FILE="+envFile); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(envFile)
	if err != nil || string(data) != existing+marker {
		t.Fatalf("Claude tool environment changed unexpectedly: %q: %v", data, err)
	}
	if err := run(t, "claude", "claude", "SessionStart", "compact", outer.Conversation,
		"CLAUDECODE=1", "RR_EFFORT=high", "CLAUDE_ENV_FILE="+envFile); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(envFile)
	if err != nil || string(data) != existing+marker {
		t.Fatalf("repeated SessionStart duplicated the tool environment marker: %q: %v", data, err)
	}

	for _, model := range []string{"Claude-Opus-4-5", "claude-opus-4-5[1m]", "gpt-5..4", strings.Repeat("m", 129)} {
		if err := runPayload(t, "codex", "codex", map[string]string{
			"hook_event_name": "SessionStart", "session_id": r.Conversation,
			"source": "startup", "model": model,
		}); err != nil {
			t.Fatal(err)
		}
		plain := r
		plain.Model = ""
		f.assertReceipts(t, plain)
	}
}

// Ask the installed agy loader how it reads the package: as a native plugin
// with the root hooks.json, not as a Claude plugin it would have to convert.
func TestPluginAgyDiscovery(t *testing.T) {
	t.Parallel()
	agy, err := exec.LookPath("agy")
	if err != nil {
		t.Skip("Antigravity CLI is not installed")
	}
	env := []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "TMPDIR=" + t.TempDir()}
	// agy prints its help on stderr.
	help := exec.CommandContext(t.Context(), agy, "plugin", "help")
	help.Env = env
	if out, err := help.CombinedOutput(); err != nil || !strings.Contains(string(out), "validate") {
		t.Skip("installed agy predates plugin validate")
	}
	cmd := exec.CommandContext(t.Context(), agy, "plugin", "validate", "--strict", "--json", "../../plugins/rexurrect")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("agy plugin validate: %v: %s", err, out)
	}
	var report struct {
		Manifest   string `json:"manifest"`
		Name       string `json:"name"`
		Components struct {
			Hooks int `json:"hooks"`
		} `json:"components"`
	}
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatal(err)
	}
	if report.Manifest != filepath.Join(".antigravity-plugin", "plugin.json") || report.Name != "rexurrect" ||
		report.Components.Hooks != 1 {
		t.Fatalf("agy reads the package as %+v", report)
	}
}

// agy has no SessionEnd and no SessionStart on a resume, so its hook registers
// at the first model call of each turn. A subagent's turns carry no user
// prompt and must not take over the pane.
func TestPluginAgyReceiptHook(t *testing.T) {
	t.Parallel()
	outer := commandReceipt(1, "codex", "codex")
	f := newHookFixture(t)
	data, err := os.ReadFile(filepath.Join(f.pack, "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]map[string][]pluginHookCommand
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	handlers := config["rexurrect"]["PreInvocation"]
	if len(config) != 1 || len(config["rexurrect"]) != 1 || len(handlers) != 1 {
		t.Fatalf("unexpected agy hook configuration: %+v", config)
	}
	command := handlers[0]
	if command.Type != "command" || command.Timeout <= 0 || command.Timeout > 30 {
		t.Fatalf("invalid agy handler: %+v", command)
	}
	// The model ID names the effort, so the launch effort is never recorded.
	want := commandReceipt(4, "agy", "agy")
	want.Key, want.Model, want.Effort = outer.Key, "gemini-4-neon-high", ""
	// agy runs a plugin's hooks in the plugin folder with the session's
	// environment, which names the conversation in ANTIGRAVITY_CONVERSATION_ID,
	// and reads every handler's stdout as JSON.
	run := func(t *testing.T, payload []byte, extra ...string) {
		t.Helper()
		env := append([]string{"RR_HARNESS=agy", "RR_HOST=agy", "RR_MODEL=launch-model", "RR_EFFORT=high",
			"ANTIGRAVITY_CONVERSATION_ID=" + want.Conversation}, extra...)
		if out, err := f.runHook(t, command, f.pack, payload, env...); err != nil || out != "{}" {
			t.Fatalf("agy hook: %v, stdout %q, want {}", err, out)
		}
	}
	turn := func(change func(map[string]any)) []byte {
		payload := map[string]any{"hookEventName": "PreInvocation", "conversationId": want.Conversation,
			"invocationNum": 0, "lastUserInput": "fix the failing test", "modelName": want.Model}
		if change != nil {
			change(payload)
		}
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	if err := f.client.SetReceipt(t.Context(), f.dir, outer); err != nil {
		t.Fatal(err)
	}
	before := f.receiptFile(t)
	for _, tc := range []struct {
		name    string
		payload []byte
		extra   []string
	}{
		{"subagent", turn(func(p map[string]any) { p["lastUserInput"] = "" }), nil},
		{"later-invocation", turn(func(p map[string]any) { p["invocationNum"] = 1 }), nil},
		{"session-start", turn(func(p map[string]any) {
			p["hookEventName"] = "SessionStart"
			delete(p, "invocationNum")
		}), nil},
		{"under-claude", turn(nil), []string{"CLAUDECODE=1"}},
		{"foreign-host", turn(nil), []string{"RR_HOST=claude"}},
		// A failed registration must not fail the turn.
		{"registration-fails", turn(nil), []string{"REXURRECT_STATE_DIR=" + filepath.Join(f.pack, "hooks.json")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run(t, tc.payload, tc.extra...)
			if !bytes.Equal(before, f.receiptFile(t)) {
				t.Fatal("skipped agy hook changed the enclosing receipt")
			}
		})
	}
	for _, tc := range []struct {
		name, model string
		payload     []byte
	}{
		{"turn", want.Model, turn(nil)},
		// A prompt far past the 64 KiB the Claude and Codex hooks accept.
		{"long-prompt", want.Model, turn(func(p map[string]any) { p["lastUserInput"] = strings.Repeat("x", 128<<10) })},
		{"launch-model", "launch-model", turn(func(p map[string]any) { p["modelName"] = "" })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Each case starts from the enclosing receipt, so it passes only by
			// registering itself.
			if err := f.client.SetReceipt(t.Context(), f.dir, outer); err != nil {
				t.Fatal(err)
			}
			run(t, tc.payload)
			r := want
			r.Model = tc.model
			f.assertReceipts(t, r)
		})
	}
}

// paneEnv is the environment a Rex pane gives the launcher and hooks: the
// pane's block (since Rex 0.1.0-preview.23 terminals no longer name their
// session), the rexurrect endpoint and state directory, and a PATH that
// resolves the fixture executables first.
func paneEnv(home, bin, server, stateDir string) []string {
	return []string{
		"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin",
		"REX_BLOCK=" + agentReceipt(1, "").BlockID,
		"REXURRECT_SERVER=" + server, "REXURRECT_STATE_DIR=" + stateDir,
	}
}

type launchCase struct {
	name, host, command string
	args, env           []string
	agent, clear, want  int
	// owner is the RR_HARNESS the agent must see; empty means a plain launch
	// with blank markers and no cleanup.
	owner         string
	model, effort string
	// wantArgs defaults to args.
	wantArgs []string
}

func (tc launchCase) owned() bool { return tc.owner != "" }

// agentHosts are the agent types the launcher runs, each with a fish entry
// point named after it.
var agentHosts = []string{"codex", "claude", "omp", "agy"}

func fishEntries() []string {
	entries := make([]string, len(agentHosts))
	for i, host := range agentHosts {
		entries[i] = host + ".fish"
	}
	return entries
}

// launchFixture installs fake agentHosts and rexurrect executables that
// record what the launcher passed them, next to the packaged shell files.
func launchFixture(t *testing.T) (bin string) {
	t.Helper()
	pack, err := filepath.Abs("../../plugins/rexurrect")
	if err != nil {
		t.Fatal(err)
	}
	bin = t.TempDir()
	agent := `#!/bin/sh
[ "${RR_HARNESS:-}" = "$RR_EXPECT_OWNER" ] || exit 91
[ "$RR_ACCOUNT_SENTINEL" = keep-me ] || exit 92
[ "${RR_MODEL:-}" = "$RR_EXPECT_MODEL" ] || exit 93
[ "${RR_EFFORT:-}" = "$RR_EXPECT_EFFORT" ] || exit 94
[ "${RR_HOST:-}" = "$RR_EXPECT_HOST" ] || exit 95
# An owned agent is the launcher's direct child and gets its pid; a plain launch gets none.
if [ -n "${RR_HOST:-}" ]; then [ "${RR_LAUNCHER_PID:-}" = "$PPID" ] || exit 96; else [ -z "${RR_LAUNCHER_PID:-}" ] || exit 96; fi
printf '%s\n' "$@" > "$RR_ARGS_PATH"
exit "$RR_AGENT_STATUS"
`
	clear := `#!/bin/sh
printf '%s\n' "$@" >> "$RR_CLEAR_PATH"
exit "$RR_CLEAR_STATUS"
`
	scripts := map[string]string{"rexurrect": clear}
	for _, host := range agentHosts {
		scripts[host] = agent
	}
	for name, content := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range append([]string{"rexurrect-launch", "rexurrect.sh"}, fishEntries()...) {
		if err := os.Symlink(filepath.Join(pack, "shell", name), filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

// checkLaunch runs one shell command through the fixture and checks the
// arguments the agent saw, the exit status, and the cleanup call.
func checkLaunch(t *testing.T, bin string, tc launchCase, path string, args ...string) {
	t.Helper()
	if tc.wantArgs == nil {
		tc.wantArgs = tc.args
	}
	if tc.model == "" {
		tc.model = "default-model"
	}
	if tc.effort == "" {
		tc.effort = "medium"
	}
	host := ""
	if tc.owned() {
		host = tc.host
	}
	argsPath, clearPath := filepath.Join(t.TempDir(), "args"), filepath.Join(t.TempDir(), "clear")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = append(paneEnv(filepath.Dir(bin), bin, "unix:///private/tmp/rex-plugin-test-unused", filepath.Join(bin, "saved")),
		"XDG_CONFIG_HOME="+bin, "XDG_DATA_HOME="+bin,
		"RR_EXPECT_OWNER="+tc.owner, "RR_EXPECT_HOST="+host,
		"RR_MODEL=default-model", "RR_EFFORT=medium",
		"RR_EXPECT_MODEL="+tc.model, "RR_EXPECT_EFFORT="+tc.effort,
		"RR_ACCOUNT_SENTINEL=keep-me", "RR_ARGS_PATH="+argsPath, "RR_CLEAR_PATH="+clearPath,
		fmt.Sprintf("RR_AGENT_STATUS=%d", tc.agent), fmt.Sprintf("RR_CLEAR_STATUS=%d", tc.clear))
	cmd.Env = append(cmd.Env, tc.env...)
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	if status := cmd.ProcessState.ExitCode(); status != tc.want {
		t.Fatalf("launcher exit %d, want %d: %s", status, tc.want, out)
	}
	got, err := os.ReadFile(argsPath)
	if err != nil || string(got) != strings.Join(tc.wantArgs, "\n")+"\n" {
		t.Fatalf("launcher changed arguments: %q, want %q: %v", got, tc.wantArgs, err)
	}
	data, err := os.ReadFile(clearPath)
	if !tc.owned() {
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("plain launch cleared the enclosing receipt: %q: %v", data, err)
		}
		return
	}
	if tc.agent != 0 {
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("launcher cleared the receipt of a failed agent: %q: %v", data, err)
		}
		kept := fmt.Sprintf("%s exited with status %d; not clearing the receipt of this pane", tc.command, tc.agent)
		if !strings.Contains(string(out), kept) {
			t.Fatalf("launcher output %q, want %q", out, kept)
		}
		return
	}
	r := agentReceipt(1, "")
	want := strings.Join([]string{
		"receipt", "clear", "--server", "unix:///private/tmp/rex-plugin-test-unused",
		"--state-dir", filepath.Join(bin, "saved"),
		"--block", r.BlockID, "--command", tc.command, "",
	}, "\n")
	if err != nil || string(data) != want {
		t.Fatalf("launcher cleanup: %q, want %q: %v", data, want, err)
	}
}

var (
	codexArgs  = []string{"arg with spaces", "-c", `model_reasoning_effort="high"`}
	claudeArgs = []string{"arg with spaces", "--model", "model-1.2", "--effort", "high"}
	ompArgs    = []string{"arg with spaces", "--resume", "01a15c18-8aae-7774-8c25-1eb59ff7f355"}
)

// ownedCodex is a Rex-pane launch of codex: --no-daemon is added and the
// launcher captured the effort from -c model_reasoning_effort.
func ownedCodex(name string, agent, clear, want int, env ...string) launchCase {
	return launchCase{name: name, host: "codex", command: "codex", args: codexArgs, env: env,
		agent: agent, clear: clear, want: want, owner: "codex", effort: "high",
		wantArgs: append([]string{"--no-daemon"}, codexArgs...)}
}

// plainCodex passes the arguments through untouched with blank markers.
func plainCodex(name string, args []string, env ...string) launchCase {
	return launchCase{name: name, host: "codex", command: "codex", args: args, env: env,
		agent: 7, clear: 9, want: 7}
}

func ownedClaude(name string, args []string, model, effort string) launchCase {
	return launchCase{name: name, host: "claude", command: "claude", args: args, owner: "claude",
		model: model, effort: effort}
}

// ownedOmp is a Rex-pane launch of omp: no model or effort handling, and the
// arguments pass through untouched.
func ownedOmp(name string, args []string) launchCase {
	return launchCase{name: name, host: "omp", command: "omp", args: args, owner: "omp"}
}

// plainOmp is a launch that must not own the pane.
func plainOmp(name string, env ...string) launchCase {
	return launchCase{name: name, host: "omp", command: "omp", args: ompArgs, env: env,
		agent: 7, clear: 9, want: 7}
}

func TestPluginShellHelpers(t *testing.T) {
	t.Parallel()
	bin := launchFixture(t)
	launcher := filepath.Join(bin, "rexurrect-launch")
	cases := []launchCase{
		ownedCodex("success", 0, 0, 0),
		ownedCodex("agent-failed", 7, 9, 7),
		ownedCodex("clear-failed", 0, 9, 9),
		{name: "explicit-no-daemon", host: "codex", command: "codex", owner: "codex", effort: "high",
			args: append([]string{"--no-daemon"}, codexArgs...)},
		{name: "literal-no-daemon", host: "codex", command: "codex", owner: "codex", effort: "high",
			args:     append(slices.Clone(codexArgs), "--", "--no-daemon"),
			wantArgs: append(append([]string{"--no-daemon"}, codexArgs...), "--", "--no-daemon")},
		{name: "codex-model-flag", host: "codex", command: "codex", owner: "codex", model: "gpt-x",
			args: []string{"-m", "gpt-x", "prompt"}, wantArgs: []string{"--no-daemon", "-m", "gpt-x", "prompt"}},
		{name: "custom-command", host: "codex", command: "codex-work", owner: "codex-work", effort: "high",
			args: codexArgs, wantArgs: append([]string{"--no-daemon"}, codexArgs...)},
		plainCodex("missing-block", codexArgs, "REX_BLOCK="),
		plainCodex("nested-claude", codexArgs, "CLAUDECODE=1"),
		plainCodex("nested-codex", codexArgs, "CODEX_THREAD_ID=outer"),
		plainCodex("preset-owner", codexArgs, "RR_HARNESS=codex"),
		plainCodex("blank-preset-owner", codexArgs, "RR_HARNESS="),
		plainCodex("foreign-host", codexArgs, "RR_HOST=claude"),
		plainCodex("daemon-subcommand", []string{"agents", "--json"}),
		plainCodex("daemon-subcommand-after-options", []string{"-c", "model_reasoning_effort=high", "agents"}),
		plainCodex("daemon-subcommand-remote-control", []string{"--enable", "x", "remote-control", "status"}),
		ownedClaude("claude-success", claudeArgs, "model-1.2", "high"),
		ownedOmp("omp-success", ompArgs),
		plainOmp("omp-nested-omp", "RR_HOST=omp", "RR_HARNESS=omp"),
		plainOmp("omp-preset-launcher-pid", "RR_LAUNCHER_PID=1"),
		ownedClaude("claude-equals", []string{"--model=model-2", "--effort=low"}, "model-2", "low"),
		ownedClaude("claude-defaults", []string{"prompt"}, "", ""),
		ownedClaude("claude-after-separator", []string{"--", "--model", "ignored"}, "", ""),
		{name: "claude-custom-command", host: "claude", command: "claude-work", owner: "claude-work",
			args: claudeArgs, model: "model-1.2", effort: "high"},
		{name: "claude-nested", host: "claude", command: "claude", args: claudeArgs,
			env: []string{"CLAUDECODE=1"}, agent: 7, clear: 9, want: 7},
		// agy tool shells name their conversation in ANTIGRAVITY_CONVERSATION_ID.
		plainCodex("codex-under-agy", codexArgs, "ANTIGRAVITY_CONVERSATION_ID=outer"),
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkLaunch(t, bin, tc, "/bin/sh", append([]string{launcher, tc.host, tc.command}, tc.args...)...)
		})
	}
	t.Run("usage", func(t *testing.T) {
		t.Parallel()
		for _, args := range [][]string{{}, {"codex"}, {"vim", "vim"}, {"codex", ""}} {
			cmd := exec.CommandContext(t.Context(), "/bin/sh", append([]string{launcher}, args...)...)
			cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
			if err := cmd.Run(); err == nil || cmd.ProcessState.ExitCode() != 2 {
				t.Fatalf("launcher accepted %q: %v", args, err)
			}
		}
	})
	// An agent that cannot be executed never ran a session, so the pane's
	// receipt is kept: the launcher says so, exits 127 and clears nothing,
	// whether the binary is missing or not executable.
	t.Run("agent-not-executable", func(t *testing.T) {
		t.Parallel()
		blocked := filepath.Join(t.TempDir(), "claude")
		if err := os.WriteFile(blocked, []byte("#!/bin/sh\n"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, agent := range []string{filepath.Join(t.TempDir(), "missing"), blocked, "no-such-agent"} {
			clearPath := filepath.Join(t.TempDir(), "clear")
			cmd := exec.CommandContext(t.Context(), "/bin/sh", launcher, "claude", "claude", "--resume", "x")
			cmd.Env = append(paneEnv(filepath.Dir(bin), bin, "unix:///private/tmp/rex-plugin-test-unused", filepath.Join(bin, "saved")),
				"REXURRECT_CLAUDE="+agent, "RR_CLEAR_PATH="+clearPath, "RR_CLEAR_STATUS=0")
			out, err := cmd.CombinedOutput()
			if err == nil || cmd.ProcessState.ExitCode() != 127 || !strings.Contains(string(out), "command not found; the receipt of this pane is kept") {
				t.Fatalf("launcher with agent %s: %v, want exit 127: %s", agent, err, out)
			}
			if data, err := os.ReadFile(clearPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("launcher cleared the receipt of an agent that never ran: %q: %v", data, err)
			}
		}
	})
	// The shell entry points are one-liners; each installed shell must forward
	// through the launcher unchanged.
	entries := map[string]launchCase{
		"codex":  ownedCodex("codex", 0, 0, 0),
		"claude": ownedClaude("claude", []string{"x", "--model", "model-1.2", "--effort", "high"}, "model-1.2", "high"),
		"omp":    ownedOmp("omp", []string{"x", "--resume", "abc"}),
		"agy": {name: "agy", host: "agy", command: "agy", args: []string{"x", "--model", "gemini-4-neon-high"},
			owner: "agy", model: "gemini-4-neon-high"},
	}
	invoke := map[string]string{
		"codex":  `codex 'arg with spaces' -c 'model_reasoning_effort="high"'`,
		"claude": `claude x --model model-1.2 --effort high`,
		"omp":    `omp x --resume abc`,
		"agy":    `agy x --model gemini-4-neon-high`,
	}
	source := `. "` + filepath.Join(bin, "rexurrect.sh") + `"`
	var fishSource string
	for _, entry := range fishEntries() {
		fishSource += `source "` + filepath.Join(bin, entry) + `"` + "\n"
	}
	for _, shell := range []struct {
		name, source string
		args         func(script string) []string
	}{
		{"bash", source, func(script string) []string { return []string{"--noprofile", "--norc", "-c", script} }},
		{"zsh", source, func(script string) []string { return []string{"-f", "-c", script} }},
		{"fish", fishSource,
			func(script string) []string { return []string{"--no-config", "--private", "-c", script} }},
	} {
		path, err := exec.LookPath(shell.name)
		if err != nil {
			t.Logf("%s is not installed; skipping its entry point", shell.name)
			continue
		}
		for host, tc := range entries {
			t.Run(shell.name+"/"+host, func(t *testing.T) {
				t.Parallel()
				checkLaunch(t, bin, tc, path, shell.args(shell.source+"\n"+invoke[host]+"\n")...)
			})
		}
	}
}
