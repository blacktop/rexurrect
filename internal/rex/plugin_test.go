package rex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const testConversation = "01234567-89ab-4cde-8fab-000000000001"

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
	for _, path := range []string{codex.Hooks, claude.Hooks, "hooks.json", "rex/init.lua"} {
		if _, err := os.Stat(filepath.Join(root, path)); err != nil {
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

// launcherPipe is the pipe a launcher would listen on.
type launcherPipe struct {
	path  string
	file  *os.File
	lines *bufio.Reader
}

func newLauncherPipe(t *testing.T) launcherPipe {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return launcherPipe{path: path, file: file, lines: bufio.NewReader(file)}
}

// hookFixture is a copy of the plugin next to a launcher's pipe.
type hookFixture struct {
	launcherPipe
	root, pack string
	// env is the hook environment of a pane: HOME is root and PATH finds jq.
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

// assertTold checks the lines hooks wrote to the pipe since the last call. A
// line of its own ends the read, so an empty want never waits.
func (p launcherPipe) assertTold(t *testing.T, want ...string) {
	t.Helper()
	if _, err := p.file.WriteString("end\n"); err != nil {
		t.Fatal(err)
	}
	var got []string
	for {
		line, err := p.lines.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "end\n" {
			break
		}
		got = append(got, strings.TrimSuffix(line, "\n"))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the launcher was told %q, want %q", got, want)
	}
}

func newHookFixture(t *testing.T) hookFixture {
	t.Helper()
	root := t.TempDir()
	pack := filepath.Join(root, "plugin with spaces")
	if err := os.CopyFS(pack, os.DirFS("../../plugins/rexurrect")); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(jq, filepath.Join(bin, "jq")); err != nil {
		t.Fatal(err)
	}
	pipe := newLauncherPipe(t)
	env := append(paneEnv(root, bin), "RR_PIPE="+pipe.path, "CLAUDE_PLUGIN_ROOT="+pack)
	return hookFixture{launcherPipe: pipe, root: root, pack: pack, env: env}
}

func TestPluginResumeHooks(t *testing.T) {
	t.Parallel()
	f := newHookFixture(t)
	commands := make(map[string]pluginHookCommand)
	for _, host := range []string{"codex", "claude"} {
		data, err := os.ReadFile(filepath.Join(f.pack, "hooks", host+".json"))
		if err != nil {
			t.Fatal(err)
		}
		config := decodePluginHooks(t, data)
		groups := config["SessionStart"]
		if len(config) != 1 || len(groups) != 1 || len(groups[0].Hooks) != 1 {
			t.Fatalf("unexpected %s hook configuration: %+v", host, config)
		}
		command := groups[0].Hooks[0]
		if command.Type != "command" || command.Timeout <= 0 || command.Timeout > 60 {
			t.Fatalf("invalid %s handler: %+v", host, command)
		}
		commands[host] = command
		matcher, err := regexp.Compile(groups[0].Matcher)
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
	run := func(t *testing.T, host string, change map[string]string, extra ...string) {
		t.Helper()
		payload := map[string]string{"hook_event_name": "SessionStart", "source": "startup",
			"session_id": testConversation, "model": "model-1.2"}
		maps.Copy(payload, change)
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		env := append([]string{"RR_HOST=" + host}, extra...)
		if out, err := f.runHook(t, commands[host], "", data, env...); err != nil || out != "" {
			t.Fatalf("%s hook: %v, stdout %q", host, err, out)
		}
	}
	for _, tc := range []struct {
		name, host string
		change     map[string]string
		extra      []string
		want       string
	}{
		{"codex", "codex", nil, nil, "model-1.2"},
		{"claude", "claude", nil, []string{"CLAUDECODE=1"}, "model-1.2"},
		{"no-model", "claude", map[string]string{"model": ""}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run(t, tc.host, tc.change, tc.extra...)
			f.assertTold(t, testConversation+" "+tc.want)
		})
	}
	// A launcher that was killed leaves a pipe no one reads.
	orphan := filepath.Join(f.root, "orphan")
	if err := syscall.Mkfifo(orphan, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, host string
		change     map[string]string
		extra      []string
	}{
		{"missing-host", "codex", nil, []string{"RR_HOST="}},
		{"foreign-host", "codex", nil, []string{"RR_HOST=claude"}},
		{"nested-claude", "codex", nil, []string{"CLAUDECODE=1"}},
		{"nested-codex", "codex", nil, []string{"CODEX_THREAD_ID=outer"}},
		{"claude-under-codex", "claude", nil, []string{"CODEX_THREAD_ID=outer"}},
		{"claude-under-agy", "claude", nil, []string{"ANTIGRAVITY_CONVERSATION_ID=outer"}},
		{"no-launcher", "codex", nil, []string{"RR_PIPE="}},
		{"launcher-gone", "codex", nil, []string{"RR_PIPE=" + filepath.Join(f.root, "gone")}},
		{"launcher-killed", "codex", nil, []string{"RR_PIPE=" + orphan}},
		{"other-event", "claude", map[string]string{"hook_event_name": "SessionEnd"}, nil},
		{"claude-subagent", "claude", map[string]string{"agent_id": "child-agent"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run(t, tc.host, tc.change, tc.extra...)
			f.assertTold(t)
		})
	}

	envFile := filepath.Join(f.root, "claude-tool-environment")
	const existing = "export KEEP_EXISTING='yes'\n"
	if err := os.WriteFile(envFile, []byte(existing), 0600); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"resume", "compact"} {
		run(t, "claude", map[string]string{"source": source}, "CLAUDECODE=1", "CLAUDE_ENV_FILE="+envFile)
		data, err := os.ReadFile(envFile)
		if err != nil || string(data) != existing+"export RR_HOST=''\n" {
			t.Fatalf("Claude tool environment after %s: %q: %v", source, data, err)
		}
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

// agy fires no SessionStart on a resume, so its hook reports at the first model
// call of each turn. A subagent's turns carry no user prompt and must not take
// over the pane.
func TestPluginAgyResumeHook(t *testing.T) {
	t.Parallel()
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
	const model = "gemini-4-neon-high"
	for _, tc := range []struct {
		name   string
		change map[string]any
		extra  []string
		want   string
	}{
		{"turn", nil, nil, testConversation + " " + model},
		// Every payload repeats the whole prompt.
		{"long-prompt", map[string]any{"lastUserInput": strings.Repeat("x", 128<<10)}, nil, testConversation + " " + model},
		{"no-model", map[string]any{"modelName": ""}, nil, testConversation + " "},
		{"subagent", map[string]any{"lastUserInput": ""}, nil, ""},
		{"later-invocation", map[string]any{"invocationNum": 1}, nil, ""},
		{"session-start", map[string]any{"hookEventName": "SessionStart", "invocationNum": nil}, nil, ""},
		{"under-claude", nil, []string{"CLAUDECODE=1"}, ""},
		{"foreign-host", nil, []string{"RR_HOST=claude"}, ""},
		// A failed report must not fail the turn.
		{"launcher-gone", nil, []string{"RR_PIPE=" + filepath.Join(f.root, "gone")}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := map[string]any{"hookEventName": "PreInvocation", "conversationId": testConversation,
				"invocationNum": 0, "lastUserInput": "fix the failing test", "modelName": model}
			maps.Copy(payload, tc.change)
			data, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			// agy runs a plugin's hooks in the plugin folder with the session's
			// environment, which names the conversation, and reads every
			// handler's stdout as JSON.
			env := append([]string{"RR_HOST=agy", "ANTIGRAVITY_CONVERSATION_ID=" + testConversation}, tc.extra...)
			if out, err := f.runHook(t, command, f.pack, data, env...); err != nil || out != "{}" {
				t.Fatalf("agy hook: %v, stdout %q, want {}", err, out)
			}
			if tc.want == "" {
				f.assertTold(t)
				return
			}
			f.assertTold(t, tc.want)
		})
	}
}
