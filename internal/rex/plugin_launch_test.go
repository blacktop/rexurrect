package rex

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	resumeToken = "terminal-secret"
	retryPrompt = "Press Enter to resume the conversation again"
	// noTokenWarning is printed by a launch Rex gave no token.
	noTokenWarning = "Rex cannot resume this conversation"
	// offline makes the first network check of a launch fail.
	offline = "RR_OFFLINE=1"
)

// paneEnv is the environment a Rex pane gives the launcher and hooks, with a
// PATH that resolves the fixture executables first.
func paneEnv(home, bin string) []string {
	return []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin", "REX_BLOCK=block:test"}
}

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

type launchCase struct {
	name, host, command string
	args, env           []string
	// status is what the agent exits with, and so must the launcher.
	status int
	// owned means the pane's own agent: it can name its conversation to Rex. Any
	// other launch is plain, with a blank RR_HOST and no report.
	owned bool
	// model and effort are what Rex must be told.
	model, effort string
	// wantArgs defaults to args.
	wantArgs []string
}

// launchFixture installs fake agents that check their environment, record
// their arguments and name their conversation the way a hook does, next to the
// packaged shell files.
func launchFixture(t *testing.T) (bin string) {
	t.Helper()
	pack, err := filepath.Abs("../../plugins/rexurrect")
	if err != nil {
		t.Fatal(err)
	}
	bin = t.TempDir()
	agent := `#!/bin/sh
[ -z "${OSC7577_TOKEN+set}" ] || exit 90
[ "$RR_ACCOUNT_SENTINEL" = keep-me ] || exit 91
[ "${RR_HOST-unset}" = "$RR_EXPECT_HOST" ] || exit 92
printf '%s\n' "$@" > "$RR_RECORD/args"
# An owned agent is the launcher's direct child and gets its pid.
if [ -n "$RR_HOST" ]; then
	[ "${RR_LAUNCHER_PID:-}" = "$PPID" ] || exit 93
	echo "$PPID" > "$RR_RECORD/launcher"
	printf '%s\n' "$RR_CONVERSATION" 1<>"$RR_PIPE"
fi
# Only the first run fails.
read -r status < "$RR_RECORD/status"
echo 0 > "$RR_RECORD/status"
exit "$status"
`
	for _, host := range agentHosts {
		if err := os.WriteFile(filepath.Join(bin, host), []byte(agent), 0700); err != nil {
			t.Fatal(err)
		}
	}
	// The launcher's network check. Offline, the wait ends with a Ctrl-C.
	curl := `#!/bin/sh
[ -n "${RR_OFFLINE:-}" ] || exit 0
mkdir "$RR_RECORD/checked" 2>/dev/null && exit 6
echo waiting
kill -INT 0
`
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range append([]string{"rexurrect-launch", "rexurrect.sh"}, fishEntries()...) {
		if err := os.Symlink(filepath.Join(pack, "shell", name), filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

// launchEnv is the pane environment for one launch. record is where the fake
// agent keeps what it saw, and starts with the status it must exit with. The
// launch must leave no temporary files behind.
func launchEnv(t *testing.T, bin string, tc launchCase) (env []string, record string) {
	t.Helper()
	record = t.TempDir()
	if err := os.WriteFile(filepath.Join(record, "status"), fmt.Appendln(nil, tc.status), 0600); err != nil {
		t.Fatal(err)
	}
	host := ""
	if tc.owned {
		host = tc.host
	}
	temp := filepath.Join(record, "tmp")
	if err := os.Mkdir(temp, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if left, err := os.ReadDir(temp); err != nil || len(left) != 0 {
			t.Errorf("the launcher left files behind: %v %v", left, err)
		}
	})
	env = append(paneEnv(bin, bin), "TMPDIR="+temp, "TERM=xterm-256color",
		"XDG_CONFIG_HOME="+filepath.Join(bin, "config"), "XDG_DATA_HOME="+record,
		"OSC7577_TOKEN="+resumeToken, "RR_CONVERSATION="+testConversation, "RR_RECORD="+record,
		"RR_EXPECT_HOST="+host, "RR_ACCOUNT_SENTINEL=keep-me")
	return append(env, tc.env...), record
}

// runInTerminal runs a command on a terminal of its own, as a Rex pane does,
// and types one of answers at each retry prompt. It returns everything the
// terminal received and the exit status.
func runInTerminal(t *testing.T, env, answers []string, command ...string) ([]byte, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/script", append([]string{"-q", "/dev/null"}, command...)...)
	cmd.Env, cmd.WaitDelay = env, time.Second
	keyboard, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	screen, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	// A test started in the background ignores Ctrl-C, and so would the command:
	// a shell cannot trap a signal it inherited as ignored. A signal the test
	// handles while it starts the command is back to normal there.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	err = cmd.Start()
	signal.Stop(interrupts)
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	for buf, typed := make([]byte, 4096), 0; ; {
		n, err := screen.Read(buf)
		out = append(out, buf[:n]...)
		if typed < len(answers) && bytes.Count(out, []byte(retryPrompt)) > typed {
			if _, err := io.WriteString(keyboard, answers[typed]); err != nil {
				t.Fatal(err)
			}
			typed++
		}
		if err != nil {
			break
		}
	}
	if err := cmd.Wait(); err != nil && cmd.ProcessState == nil || ctx.Err() != nil {
		t.Fatalf("terminal command: %v (%v): %q", err, ctx.Err(), out)
	}
	return out, cmd.ProcessState.ExitCode()
}

// resumeReport is one OSC 7577 record: the process it belongs to and the
// command that brings it back.
type resumeReport struct {
	pid  string
	argv []string
}

var resumeSequence = regexp.MustCompile(`\x1b\]7577;(pid=(\d+):time=(\d+):argv=([A-Za-z0-9+/=,]+)):mac=([0-9a-f]{64})\x1b\\`)

func resumeReports(t *testing.T, screen []byte) []resumeReport {
	t.Helper()
	var reports []resumeReport
	for _, m := range resumeSequence.FindAllSubmatch(screen, -1) {
		if sum := sha256.Sum256(fmt.Appendf(nil, "%s:%s", m[1], resumeToken)); hex.EncodeToString(sum[:]) != string(m[5]) {
			t.Fatalf("report is not signed with the terminal's token: %q", m[0])
		}
		if at, err := strconv.ParseInt(string(m[3]), 10, 64); err != nil || time.Since(time.Unix(at, 0)).Abs() > time.Minute {
			t.Fatalf("report time %s is not now: %v", m[3], err)
		}
		report := resumeReport{pid: string(m[2])}
		for word := range strings.SplitSeq(string(m[4]), ",") {
			data, err := base64.StdEncoding.DecodeString(word)
			if err != nil {
				t.Fatal(err)
			}
			report.argv = append(report.argv, string(data))
		}
		reports = append(reports, report)
	}
	if started := bytes.Count(screen, []byte("\x1b]7577")); started != len(reports) || bytes.Contains(screen, []byte(resumeToken)) {
		t.Fatalf("%d of %d reports are well formed, or the token was printed: %q", len(reports), started, screen)
	}
	return reports
}

func resumeWords(host, command, conversation, model, effort string) []string {
	return []string{"rexurrect-launch", "resume", host, command, conversation, cmp.Or(model, "_"), cmp.Or(effort, "_")}
}

func readRecord(t *testing.T, record, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(record, name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(string(data), "\n")
}

// checkWait checks that only agy and Codex wait for the network, only to resume
// a conversation, and only once.
func checkWait(t *testing.T, tc launchCase, screen []byte) {
	t.Helper()
	want := 0
	if (tc.host == "agy" || tc.host == "codex") && slices.Contains(tc.env, offline) &&
		slices.Contains(tc.wantArgs, testConversation) {
		want = 1
	}
	if got := bytes.Count(screen, []byte("waiting")); got != want {
		t.Fatalf("waited for the network %d times, want %d: %q", got, want, screen)
	}
}

// checkLaunch runs one shell command through the fixture and checks the
// arguments the agent saw, the exit status, and what Rex was told.
func checkLaunch(t *testing.T, bin string, tc launchCase, command ...string) {
	t.Helper()
	if tc.wantArgs == nil {
		tc.wantArgs = tc.args
	}
	env, record := launchEnv(t, bin, tc)
	screen, status := runInTerminal(t, env, nil, command...)
	if status != tc.status {
		t.Fatalf("launcher exit %d, want %d: %q", status, tc.status, screen)
	}
	checkWait(t, tc, screen)
	if got := readRecord(t, record, "args"); got != strings.Join(tc.wantArgs, "\n") {
		t.Fatalf("launcher changed arguments: %q, want %q", got, tc.wantArgs)
	}
	var want []resumeReport
	if tc.owned {
		want = []resumeReport{{readRecord(t, record, "launcher"),
			resumeWords(tc.host, tc.command, testConversation, tc.model, tc.effort)}}
	}
	if reports := resumeReports(t, screen); !reflect.DeepEqual(reports, want) {
		t.Fatalf("Rex was told %+v, want %+v", reports, want)
	}
}

var (
	codexArgs  = []string{"arg with spaces", "-c", `model_reasoning_effort="high"`}
	claudeArgs = []string{"arg with spaces", "--model", "model-1.2", "--effort", "high"}
	ompArgs    = []string{"arg with spaces", "--resume", "01a15c18-8aae-7774-8c25-1eb59ff7f355"}
)

// ownedCodex is a Rex-pane launch of codex: --no-daemon is added.
func ownedCodex(name string, args []string, env ...string) launchCase {
	return launchCase{name: name, host: "codex", command: "codex", args: args, owned: true, env: env,
		wantArgs: append([]string{"--no-daemon"}, args...)}
}

// plain is a launch that must not own the pane: its arguments pass through
// untouched and its RR_HOST is blank.
func plain(name, host string, args []string, env ...string) launchCase {
	return launchCase{name: name, host: host, command: host, args: args, env: env, status: 7}
}

func ownedClaude(name string, args []string, model, effort string) launchCase {
	return launchCase{name: name, host: "claude", command: "claude", args: args, owned: true,
		model: model, effort: effort}
}

func TestPluginLauncher(t *testing.T) {
	t.Parallel()
	requireLoginShell(t)
	bin := launchFixture(t)
	launcher := filepath.Join(bin, "rexurrect-launch")
	failed, defaults := ownedCodex("agent-failed", codexArgs), ownedClaude("claude-defaults", []string{"prompt"}, "outer-model", "low")
	failed.status, defaults.env = 7, []string{"RR_MODEL=outer-model", "RR_EFFORT=low"}
	for _, tc := range []launchCase{
		ownedCodex("success", codexArgs),
		failed,
		{name: "explicit-no-daemon", host: "codex", command: "codex", owned: true,
			args: append([]string{"--no-daemon"}, codexArgs...)},
		ownedCodex("literal-no-daemon", append(slices.Clone(codexArgs), "--", "--no-daemon")),
		// Codex restores its own model, so the option's is not recorded.
		ownedCodex("codex-model-flag", []string{"--model", "gpt-x", "prompt"}),
		plain("missing-block", "codex", codexArgs, "REX_BLOCK="),
		plain("nested-claude", "codex", codexArgs, "CLAUDECODE=1"),
		plain("nested-codex", "codex", codexArgs, "CODEX_THREAD_ID=outer"),
		// agy tool shells name their conversation in ANTIGRAVITY_CONVERSATION_ID.
		plain("nested-agy", "codex", codexArgs, "ANTIGRAVITY_CONVERSATION_ID=outer"),
		plain("claude-nested", "claude", claudeArgs, "CLAUDECODE=1"),
		plain("blank-host", "codex", codexArgs, "RR_HOST="),
		plain("foreign-host", "codex", codexArgs, "RR_HOST=claude"),
		plain("omp-nested-omp", "omp", ompArgs, "RR_HOST=omp"),
		plain("daemon-subcommand", "codex", []string{"agents", "--json"}),
		plain("daemon-subcommand-after-options", "codex", []string{"-c", "model_reasoning_effort=high", "agents"}),
		plain("daemon-subcommand-remote-control", "codex", []string{"--enable", "x", "remote-control", "status"}),
		ownedClaude("claude-success", claudeArgs, "model-1.2", "high"),
		ownedClaude("claude-equals", []string{"--model=model-2", "--effort=low"}, "model-2", "low"),
		defaults,
		ownedClaude("claude-after-separator", []string{"--", "--model", "ignored"}, "", ""),
		{name: "claude-custom-command", host: "claude", command: "claude-work", owned: true,
			args: claudeArgs, model: "model-1.2", effort: "high"},
		{name: "omp-success", host: "omp", command: "omp", args: ompArgs, owned: true,
			env: []string{"RR_MODEL=ignored", "RR_EFFORT=high"}},
		{name: "agy-conversation-offline", host: "agy", command: "agy", owned: true,
			args: []string{"--conversation", testConversation}, env: []string{offline}},
		ownedCodex("codex-resume-offline", []string{"-m", "gpt-x", "resume", testConversation}, offline),
		ownedCodex("codex-prompt-offline", []string{"resume the build"}, offline),
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkLaunch(t, bin, tc, append([]string{"/bin/sh", launcher, tc.host, tc.command}, tc.args...)...)
		})
	}
	// The agent's tools can write to the pipe too: only a conversation ID and a
	// plain model may reach Rex, and nothing they write may end the launcher. A
	// model a hook names replaces the one from the launch arguments.
	t.Run("hostile-pipe", func(t *testing.T) {
		t.Parallel()
		const flood = "x; touch /tmp/no\n-c model\n$(id) m\n"
		tc := launchCase{host: "claude", command: "claude", owned: true}
		tc.env = []string{"RR_CONVERSATION=" + flood + testConversation + " --dangerous $(id)\n" +
			testConversation + " hook-model\n" + testConversation}
		env, record := launchEnv(t, bin, tc)
		screen, status := runInTerminal(t, env, nil, "/bin/sh", launcher, "claude", "claude", "--model", "launch-model")
		var want []resumeReport
		for _, model := range []string{"", "hook-model", "launch-model"} {
			want = append(want, resumeReport{readRecord(t, record, "launcher"),
				resumeWords("claude", "claude", testConversation, model, "")})
		}
		if reports := resumeReports(t, screen); status != 0 || !reflect.DeepEqual(reports, want) {
			t.Fatalf("exit %d, Rex was told %+v, want %+v", status, reports, want)
		}
	})
	// The pipe is in the temporary folder, which an agent may empty.
	t.Run("pipe-deleted", func(t *testing.T) {
		t.Parallel()
		agent := filepath.Join(t.TempDir(), "agent")
		if err := os.WriteFile(agent, []byte("#!/bin/sh\nrm \"$RR_PIPE\"\nrmdir \"${RR_PIPE%/*}\"\nexit 7\n"), 0700); err != nil {
			t.Fatal(err)
		}
		env, _ := launchEnv(t, bin, launchCase{env: []string{"REXURRECT_CLAUDE=" + agent}})
		if screen, status := runInTerminal(t, env, nil, "/bin/sh", launcher, "claude", "claude"); status != 7 ||
			bytes.Contains(screen, []byte("rexurrect-launch")) {
			t.Fatalf("exit %d, want the agent's 7 and no complaint: %q", status, screen)
		}
	})
	t.Run("no-token", func(t *testing.T) {
		t.Parallel()
		tc := plain("", "claude", []string{"x"}, "OSC7577_TOKEN=")
		env, _ := launchEnv(t, bin, tc)
		screen, status := runInTerminal(t, env, nil, "/bin/sh", launcher, "claude", "claude", "x")
		// The fake agent stops where it sees that it owns the pane.
		if status != 92 || !bytes.Contains(screen, []byte(noTokenWarning)) {
			t.Fatalf("exit %d without a warning: %q", status, screen)
		}
	})
	t.Run("missing-agent", func(t *testing.T) {
		t.Parallel()
		env, _ := launchEnv(t, bin, launchCase{env: []string{"REXURRECT_CLAUDE=no-such-agent"}})
		if screen, status := runInTerminal(t, env, nil, "/bin/sh", launcher, "claude", "claude"); status != 127 ||
			len(resumeReports(t, screen)) != 0 {
			t.Fatalf("exit %d, want 127 and no report: %q", status, screen)
		}
	})
}

func TestPluginLauncherUsage(t *testing.T) {
	t.Parallel()
	bin := launchFixture(t)
	for _, args := range [][]string{
		{}, {"codex"}, {"vim", "vim"}, {"codex", ""},
		{"resume", "claude", "claude", testConversation, "_"},
		{"resume", "vim", "vim", testConversation, "_", "_"},
		{"resume", "claude", "claude;id", testConversation, "_", "_"},
		{"resume", "claude", "-c", testConversation, "_", "_"},
	} {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", append([]string{filepath.Join(bin, "rexurrect-launch")}, args...)...)
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
		if err := cmd.Run(); err == nil || cmd.ProcessState.ExitCode() != 2 {
			t.Fatalf("launcher accepted %q: %v", args, err)
		}
	}
}

// shellEntries is the code that loads the entry points in bin.
func shellEntries(bin string) (posix, fish string) {
	for _, entry := range fishEntries() {
		fish += fmt.Sprintf("source %q\n", filepath.Join(bin, entry))
	}
	return fmt.Sprintf(". %q\n", filepath.Join(bin, "rexurrect.sh")), fish
}

// pluginShells are the shells with an entry point, their flags for running a
// script without the user's configuration, and the code that loads the entries.
func pluginShells(t *testing.T, bin string) map[string][]string {
	t.Helper()
	posix, fish := shellEntries(bin)
	shells := make(map[string][]string)
	for name, args := range map[string][]string{
		"bash": {"--noprofile", "--norc", "-c", posix},
		"zsh":  {"-f", "-c", posix},
		"fish": {"--no-config", "--private", "-c", fish},
	} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Logf("%s is not installed; skipping its entry point", name)
			continue
		}
		shells[name] = append([]string{path}, args...)
	}
	return shells
}

// The shell entry points are one-liners; each installed shell must forward
// through the launcher unchanged.
func TestPluginShellHelpers(t *testing.T) {
	t.Parallel()
	requireLoginShell(t)
	bin := launchFixture(t)
	invoke := map[string]launchCase{
		`codex 'arg with spaces' -c 'model_reasoning_effort="high"'`: ownedCodex("codex", codexArgs),
		`claude x --model model-1.2 --effort high`: ownedClaude("claude",
			[]string{"x", "--model", "model-1.2", "--effort", "high"}, "model-1.2", "high"),
		`omp x --resume abc`: {name: "omp", host: "omp", command: "omp", args: []string{"x", "--resume", "abc"}, owned: true},
		`agy x --model gemini-4-neon-high`: {name: "agy", host: "agy", command: "agy",
			args: []string{"x", "--model", "gemini-4-neon-high"}, env: []string{"RR_EFFORT=high"},
			owned: true, model: "gemini-4-neon-high"},
	}
	for shell, command := range pluginShells(t, bin) {
		for line, tc := range invoke {
			t.Run(shell+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				command := slices.Clone(command)
				command[len(command)-1] += line + "\n"
				checkLaunch(t, bin, tc, command...)
			})
		}
	}
}

// Rex runs `rexurrect-launch resume`, which starts the conversation through the
// user's own command and stays the process Rex watches.
func TestPluginLauncherResume(t *testing.T) {
	t.Parallel()
	requireLoginShell(t)
	bin := launchFixture(t)
	// A wrapper with an account of its own, as a user's shell config defines it.
	posix, fish := shellEntries(bin)
	posix += "claude-work() { RR_ACCOUNT_SENTINEL=keep-me rexurrect-launch claude claude-work \"$@\"; }\n"
	fish += "function claude-work\n  env RR_ACCOUNT_SENTINEL=keep-me rexurrect-launch claude claude-work $argv\nend\n"
	// The login shell need not be the one with the wrapper. There the same name
	// is the plain agent, without the account.
	posix += "claude-posix() { RR_ACCOUNT_SENTINEL=keep-me rexurrect-launch claude claude-posix \"$@\"; }\n"
	fish += "function claude-fish\n  env RR_ACCOUNT_SENTINEL=keep-me rexurrect-launch claude claude-fish $argv\nend\n"
	for _, name := range []string{"claude-posix", "claude-fish"} {
		if err := os.Symlink("claude", filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(bin, "config", "fish"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{".zshrc": posix, ".bashrc": posix, "config/fish/config.fish": fish} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	type resumeCase struct {
		launchCase
		answers []string
		runs    int
		want    int
	}
	one := func(tc launchCase, wantArgs ...string) resumeCase {
		tc.owned, tc.wantArgs = true, wantArgs
		return resumeCase{launchCase: tc, runs: 1}
	}
	work := one(launchCase{host: "claude", command: "claude-work", model: "opus",
		env: []string{"RR_ACCOUNT_SENTINEL="}}, "--resume", testConversation, "--model", "opus")
	cases := []resumeCase{
		one(launchCase{name: "codex", host: "codex", command: "codex", model: "gpt-x", effort: "high", env: []string{offline}},
			"--no-daemon", "resume", testConversation),
		one(launchCase{name: "claude", host: "claude", command: "claude", model: "opus", effort: "max", env: []string{offline}},
			"--resume", testConversation, "--model", "opus", "--effort", "max"),
		one(launchCase{name: "omp", host: "omp", command: "omp"}, "--resume", testConversation),
		one(launchCase{name: "agy", host: "agy", command: "agy", model: "gemini-4-neon-high"},
			"--conversation", testConversation, "--model", "gemini-4-neon-high"),
		one(launchCase{name: "agy-offline", host: "agy", command: "agy", env: []string{offline}},
			"--conversation", testConversation),
	}
	inPosix := work
	inPosix.name, inPosix.command = "wrapper-only-in-zsh-and-bash", "claude-posix"
	retried, interrupted, left := work, work, work
	retried.name, retried.status, retried.answers, retried.runs = "killed-then-retried", 137, []string{"\n"}, 2
	interrupted.name, interrupted.status, interrupted.answers, interrupted.want = "killed-then-ctrl-c", 137, []string{"\x03"}, 130
	left.name, left.status, left.want = "left-with-ctrl-c", 130, 130
	// A wrapper can be an executable too, which a shell runs differently.
	script := retried
	script.name, script.command = "killed-script-then-retried", "claude-script"
	if err := os.WriteFile(filepath.Join(bin, script.command), []byte(`#!/bin/sh
RR_ACCOUNT_SENTINEL=keep-me rexurrect-launch claude claude-script "$@"
`), 0700); err != nil {
		t.Fatal(err)
	}
	cases = append(cases, retried, interrupted, left, script, inPosix)
	if path, err := exec.LookPath("fish"); err == nil {
		// A zsh that hands over to fish at startup runs nothing it was given.
		zdotdir := t.TempDir()
		if err := os.WriteFile(filepath.Join(zdotdir, ".zshrc"), []byte("exec "+path+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		inFish := work
		inFish.name, inFish.command = "wrapper-only-in-fish", "claude-fish"
		inFish.env = append(inFish.env, "ZDOTDIR="+zdotdir)
		cases = append(cases, inFish)
	}
	// macOS's own shells are older than the ones Homebrew installs.
	paths := []string{"/bin/bash", "/bin/zsh"}
	for _, shell := range []string{"fish", "zsh", "bash"} {
		if path, err := exec.LookPath(shell); err != nil {
			t.Logf("%s is not on PATH; skipping its resume", shell)
		} else if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	for _, path := range paths {
		for _, tc := range cases {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				env, record := launchEnv(t, bin, tc.launchCase)
				env = append(env, "SHELL="+path)
				words := resumeWords(tc.host, tc.command, testConversation, tc.model, tc.effort)
				screen, status := runInTerminal(t, env, tc.answers, append([]string{"/bin/sh", "-c",
					`echo $$ > "$RR_RECORD/resumer"; exec "$@"`, "sh"}, words...)...)
				if status != tc.want || bytes.Count(screen, []byte(retryPrompt)) != len(tc.answers) {
					t.Fatalf("resume exit %d, want %d after %d prompts: %q", status, tc.want, len(tc.answers), screen)
				}
				if bytes.Contains(screen, []byte(noTokenWarning)) {
					t.Fatalf("the user's command warned although Rex can resume it: %q", screen)
				}
				checkWait(t, tc.launchCase, screen)
				if got := readRecord(t, record, "args"); got != strings.Join(tc.wantArgs, "\n") {
					t.Fatalf("the agent got %q, want %q", got, tc.wantArgs)
				}
				// One report before the agent starts and one from each run's hook,
				// all for the process Rex started.
				want := slices.Repeat([]resumeReport{{readRecord(t, record, "resumer"), words}}, 1+tc.runs)
				if reports := resumeReports(t, screen); !reflect.DeepEqual(reports, want) {
					t.Fatalf("Rex was told %+v, want %+v", reports, want)
				}
			})
		}
	}
}

// programRecord is what Rex keeps for a pane's program and would run again.
type programRecord struct {
	Command []string `json:"command"`
	Trusted bool     `json:"trusted"`
}

// The shipped Lua rule and launcher are all Rex needs: after a server restart
// each conversation comes back through the user's wrapper, one that was quit
// stays gone, and one that failed to resume is tried again next time.
func TestProgramResumePrivateServer(t *testing.T) {
	requireLoginShell(t)
	fish, err := exec.LookPath("fish")
	if err != nil {
		t.Skipf("the wrapper of this test is a fish function: %v", err)
	}
	f := newHookFixture(t)
	bin := filepath.Join(f.root, "bin")
	// The fake Claude Code runs the shipped hook, then obeys the terminal.
	const agent = `#!/bin/sh
model=
while [ "$#" -gt 0 ]; do
	case "$1" in --model) model=$2 ;; *) id=$2 ;; esac
	shift 2
done
start() {
	echo "$ACCOUNT $id $model" >> "$ROOT/launches"
	printf '{"hook_event_name":"SessionStart","session_id":"%s"}' "$id" | sh "$HOOK" claude
}
start
[ ! -e "$ROOT/fail-$id" ] || exit 1
while read -r word id; do
	case "$word" in switch) start ;; quit) exit 0 ;; esac
done
`
	s := newIsolatedServerWithSetup(t, func(s *isolatedServer) {
		s.restore = true
		config := filepath.Join(s.root, "home", "config", "fish")
		s.client.Env = append(s.client.Env, "SHELL="+fish, "ROOT="+s.root, "HOOK="+filepath.Join(f.pack, "scripts", "receipt-hook.sh"))
		rule, readErr := os.ReadFile(filepath.Join(f.pack, "rex", "init.lua"))
		if err := errors.Join(readErr, os.MkdirAll(config, 0700),
			os.WriteFile(filepath.Join(s.root, "init.lua"), rule, 0600),
			os.WriteFile(filepath.Join(bin, "claude"), []byte(agent), 0700),
			os.Symlink(filepath.Join(f.pack, "shell", "rexurrect-launch"), filepath.Join(bin, "rexurrect-launch")),
			os.WriteFile(filepath.Join(config, "config.fish"), fmt.Appendf(nil,
				"set -gx PATH %s /usr/bin /bin\nfunction claude-work\n  env ACCOUNT=work rexurrect-launch claude claude-work $argv\nend\n", bin), 0600),
		); err != nil {
			t.Fatal(err)
		}
	})
	conversation := func(n int) string { return fmt.Sprintf("01234567-89ab-4cde-8fab-%012d", n) }
	const kept, switched, quit, failing, renamed = 1, 2, 3, 4, 5
	panes := make(map[int]createdSession)
	for _, n := range []int{kept, switched, quit, failing} {
		var created createdSession
		mustCall(t, s.client, "session.create", map[string]any{"label": strconv.Itoa(n), "initial_windows": []createWindow{{Label: "w",
			Layout: createNode{Block: &createBlock{Flavor: shellFlavor, Options: shellOptions{Shell: fish, Login: new(bool), CWD: s.root,
				InitialInput: "claude-work --session-id " + conversation(n) + " --model opus\n"}}}}}}, &created)
		panes[n] = created
	}
	call := func(n int, method string, args, result any) {
		t.Helper()
		mustCall(t, s.client, "com.superlogical.terminal."+method, map[string]any{"session_id": panes[n].ID,
			"block_id": panes[n].Windows[0].Blocks[0], "args": args}, result)
	}
	awaitRecord := func(n int, id int) {
		t.Helper()
		var want []programRecord
		if id != 0 {
			want = []programRecord{{Trusted: true, Command: resumeWords("claude", "claude-work", conversation(id), "opus", "")}}
		}
		var got struct {
			Records []programRecord `json:"records"`
		}
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			got.Records = nil
			call(n, "program_resume_records", map[string]any{}, &got)
			if slices.EqualFunc(got.Records, want, func(a, b programRecord) bool { return a.Trusted == b.Trusted && slices.Equal(a.Command, b.Command) }) {
				return
			}
		}
		t.Fatalf("pane %d: Rex keeps %+v, want %+v", n, got.Records, want)
	}
	for _, n := range []int{kept, switched, quit, failing} {
		awaitRecord(n, n)
	}
	call(switched, "write", map[string]any{"data": "switch " + conversation(renamed) + "\n"}, nil)
	call(quit, "write", map[string]any{"data": "quit\n"}, nil)
	awaitRecord(switched, renamed)
	awaitRecord(quit, 0)

	launches := filepath.Join(s.root, "launches")
	var want []string
	for _, n := range []int{kept, failing, renamed} {
		want = append(want, "work "+conversation(n)+" opus")
	}
	restart := func() {
		t.Helper()
		s.stop(t)
		if err := os.Remove(launches); err != nil {
			t.Fatal(err)
		}
		s.start(t)
		var got []string
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline) && !slices.Equal(got, want); time.Sleep(50 * time.Millisecond) {
			data, err := os.ReadFile(launches)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			got = slices.Sorted(strings.FieldsFuncSeq(string(data), func(r rune) bool { return r == '\n' }))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("Rex resumed %q, want %q", got, want)
		}
		awaitRecord(kept, kept)
		awaitRecord(switched, renamed)
		awaitRecord(quit, 0)
		awaitRecord(failing, failing)
	}
	fail := filepath.Join(s.root, "fail-"+conversation(failing))
	if err := os.WriteFile(fail, nil, 0600); err != nil {
		t.Fatal(err)
	}
	restart()
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	restart()
}
