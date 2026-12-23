package rex

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// ompHarness runs the real omp extension and fires the scripted events with ctx
// objects. Ownership is read when the extension module loads, so every scenario
// needs its own bun process.
const ompHarness = `
const scenario = JSON.parse(process.env.OMP_SCENARIO!);
const handlers: Record<string, ((event: unknown, ctx: unknown) => unknown)[]> = {};
const extension = await import(process.env.OMP_EXT!);
extension.default({
	on(event: string, handler: (event: unknown, ctx: unknown) => unknown) {
		(handlers[event] ??= []).push(handler);
	},
});

const cur = { mode: "tui", agent: "main", id: "", disk: true };
for (const step of scenario) {
	Object.assign(cur, step.ctx ?? {});
	const ctx = {
		mode: cur.mode,
		agent: cur.agent ? { kind: cur.agent } : undefined,
		sessionManager: { getSessionId: () => cur.id, isSessionOnDisk: () => cur.disk },
	};
	for (const handler of handlers[step.event] ?? []) await handler({}, ctx);
}
`

type ompStep struct {
	Event string         `json:"event"`
	Ctx   map[string]any `json:"ctx,omitzero"`
}

const (
	ompIDA = "01a15c18-8aae-7774-8c25-1eb59ff7f355"
	ompIDB = "01a161db-6d74-77be-bdb9-212f9646e748"
)

func ompEvent(event string, ctx map[string]any) ompStep { return ompStep{Event: event, Ctx: ctx} }

func ompStart(id string, disk bool) ompStep {
	return ompEvent("session_start", map[string]any{"id": id, "disk": disk})
}

func TestPluginOmpExtension(t *testing.T) {
	t.Parallel()
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Skip("bun is not installed")
	}
	extension, err := filepath.Abs("../../plugins/rexurrect/omp/rexurrect.ts")
	if err != nil {
		t.Fatal(err)
	}
	harness := filepath.Join(t.TempDir(), "harness.ts")
	if err := os.WriteFile(harness, []byte(ompHarness), 0600); err != nil {
		t.Fatal(err)
	}
	turnEnd, agentEnd := ompEvent("turn_end", nil), ompEvent("agent_end", nil)
	lifecycle := []ompStep{ompStart(ompIDA, true), turnEnd}
	for _, tc := range []struct {
		name  string
		steps []ompStep
		env   []string
		want  []string
	}{
		{name: "owner reports its session once", want: []string{ompIDA},
			steps: []ompStep{ompStart(ompIDA, true), turnEnd, agentEnd, ompEvent("session_branch", nil)}},
		{name: "fresh session reports once it is durable", want: []string{ompIDA},
			steps: []ompStep{ompStart(ompIDA, false), turnEnd, ompEvent("agent_end", map[string]any{"disk": true}), turnEnd}},
		{name: "session that never reaches disk is not reported", steps: []ompStep{ompStart(ompIDA, false), turnEnd}},
		{name: "changed session reports again", want: []string{ompIDA, ompIDB},
			steps: []ompStep{ompStart(ompIDA, true), ompEvent("session_switch", map[string]any{"id": ompIDB}), turnEnd}},
		{name: "launcher pid of another process owns nothing", env: []string{"RR_LAUNCHER_PID=1"}, steps: lifecycle},
		{name: "missing launcher pid owns nothing", env: []string{"RR_LAUNCHER_PID="}, steps: lifecycle},
		{name: "missing host owns nothing", env: []string{"RR_HOST="}, steps: lifecycle},
		{name: "missing pipe owns nothing", env: []string{"RR_PIPE="}, steps: lifecycle},
		{name: "launcher that is gone does not disturb omp", env: []string{"RR_PIPE=/nonexistent/pipe"}, steps: lifecycle},
		{name: "subagent owns nothing", steps: []ompStep{
			ompEvent("session_start", map[string]any{"id": ompIDA, "agent": "sub"}), turnEnd}},
		{name: "missing agent owns nothing", steps: []ompStep{
			ompEvent("session_start", map[string]any{"id": ompIDA, "agent": ""}), turnEnd}},
		{name: "print mode owns nothing", steps: []ompStep{
			ompEvent("session_start", map[string]any{"id": ompIDA, "mode": "print"}), turnEnd}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			scenario, err := json.Marshal(tc.steps)
			if err != nil {
				t.Fatal(err)
			}
			pipe := newLauncherPipe(t)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bun, harness)
			cmd.WaitDelay = time.Second
			// The harness is the extension's parent process only for the owner.
			cmd.Env = append(paneEnv(t.TempDir(), filepath.Dir(bun)),
				"RR_HOST=omp", "RR_LAUNCHER_PID="+strconv.Itoa(os.Getpid()), "RR_PIPE="+pipe.path,
				"OMP_EXT="+extension, "OMP_SCENARIO="+string(scenario))
			cmd.Env = append(cmd.Env, tc.env...)
			if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
				t.Fatalf("harness: %v (context: %v): %s", err, ctx.Err(), out)
			}
			pipe.assertTold(t, tc.want...)
		})
	}
}
