package rex

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/blacktop/rexurrect/internal/keychain/keychaintest"
	"github.com/blacktop/rexurrect/internal/receipt"
	"github.com/blacktop/rexurrect/internal/snapshot"
	"github.com/blacktop/rexurrect/internal/state"
)

const filesystemFlavor = "com.superlogical.fs.fs"

func mixedFixture(t *testing.T, native bool) (
	*isolatedServer, createdSession, createdSession, receipt.Receipt,
) {
	t.Helper()
	fish, err := exec.LookPath("fish")
	if err != nil {
		t.Fatal(err)
	}
	s := newIsolatedServerWithSetup(t, func(s *isolatedServer) {
		s.restore = native
		if native {
			installHook(t, s, "fish", filepath.Join(s.root, "saved"))
		}
		for i, pair := range s.client.Env {
			if path, ok := strings.CutPrefix(pair, "PATH="); ok {
				s.client.Env[i] = "PATH=" + s.root + ":" + path
			}
		}
		script := "#!/bin/sh\nset -eu\nprintf 'resumed %s\\n' \"$2\"\n"
		path := filepath.Join(s.root, "rr-test-agent")
		if err := os.WriteFile(path, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	})
	shell := map[string]any{"block": map[string]any{
		"flavor": shellFlavor, "label": "terminal",
		"options": shellOptions{Shell: fish, Login: new(bool), CWD: s.root},
	}}
	files := map[string]any{"block": map[string]any{
		"flavor": filesystemFlavor, "label": "files",
		"options": map[string]string{"working_dir": s.root},
	}}
	create := func(label string, layout any) createdSession {
		t.Helper()
		var result createdSession
		mustCall(t, s.client, "session.create", map[string]any{
			"label":           label,
			"initial_windows": []any{map[string]any{"window_label": label, "layout": layout}},
		}, &result)
		return result
	}
	mixed := create("mixed", map[string]any{"split": map[string]any{
		"direction": "horizontal", "ratio": 0.4, "before": shell, "after": files,
	}})
	dir := filepath.Join(s.root, "saved")
	resume := commandReceipt(1, "claude", "rr-test-agent")
	resume.SessionID, resume.BlockID = string(mixed.ID), string(mixed.Windows[0].Blocks[0])
	if err := s.client.SetReceipt(t.Context(), dir, resume); err != nil {
		t.Fatal(err)
	}
	fileID := snapshot.SourceID(mixed.Windows[0].Blocks[1])
	writeForeground(t, dir, fileID, "stale-command", time.Minute)
	return s, mixed, create("other", shell), resume
}

func TestSaveNonShellPrivateServer(t *testing.T) {
	s, mixed, other, resume := mixedFixture(t, true)
	dir := filepath.Join(s.root, "saved")
	agent, files := mixed.Windows[0].Blocks[0], mixed.Windows[0].Blocks[1]
	saved, err := s.client.Save(t.Context(), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	home, err := snapshot.HomeCWD()
	if err != nil {
		t.Fatal(err)
	}
	entries := saved.Report.Unsupported
	if len(entries) != 1 || entries[0].Flavor != filesystemFlavor ||
		!slices.Equal(entries[0].BlockIDs, []snapshot.SourceID{snapshot.SourceID(files)}) {
		t.Fatalf("substitution report: %+v", entries)
	}
	if len(saved.Snapshot.Sessions) != 2 || len(saved.Snapshot.Blocks()) != 3 {
		t.Fatalf("lost a session or pane: %+v", saved.Snapshot)
	}
	index := slices.IndexFunc(saved.Snapshot.Sessions, func(session snapshot.Session) bool {
		return session.ID == snapshot.SourceID(mixed.ID)
	})
	if index < 0 {
		t.Fatal("lost mixed session")
	}
	window := saved.Snapshot.Sessions[index].Windows[0]
	var leaves []snapshot.SourceID
	split := layout(window.Layout, &leaves, startCommands{typed: typedStart()}).Split
	want := []snapshot.SourceID{snapshot.SourceID(agent), snapshot.SourceID(files)}
	if split == nil || !slices.Equal(leaves, want) || split.Ratio != 0.4 ||
		split.Before.Block.Options.InitialInput != resume.InitialInput() {
		t.Fatalf("rebuild lost split or adjacent receipt: %+v %v", split, leaves)
	}
	empty := createBlock{Flavor: shellFlavor, Label: "files", Options: shellOptions{CWD: home}}
	if !reflect.DeepEqual(*split.After.Block, empty) {
		t.Fatalf("replacement: %+v", split.After.Block)
	}
	auto, err := s.client.AutoCycle(t.Context(), dir, DefaultAutoWait, privateCycleTimeout)
	if err != nil || auto.Reason != "unchanged" ||
		!reflect.DeepEqual(auto.CaptureUnsupported, entries) {
		t.Fatalf("unchanged cycle: %+v %v", auto, err)
	}
	for range 2 {
		kept, err := s.client.RestoreSaved(t.Context(), dir, saved.Generation)
		if err != nil || kept.Native != 2 || kept.Outcome != "complete" {
			t.Fatalf("matching native sessions: %+v %v", kept, err)
		}
	}

	s.stop(t)
	s.start(t)
	if err := awaitListed(t, s, []snapshot.LiveID{mixed.ID, other.ID}); err != nil {
		t.Fatal(err)
	}
	before, err := s.client.view(t.Context(), mixed.ID)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := s.client.AutoCycle(t.Context(), dir, DefaultAutoWait, privateCycleTimeout)
	if err != nil || kept.Native != 2 || kept.RestoreOutcome != "complete" {
		t.Fatalf("native recovery: %+v %v", kept, err)
	}
	if len(kept.Deliveries) != 1 || kept.Deliveries[0].BlockID != snapshot.SourceID(agent) ||
		kept.Deliveries[0].Outcome != state.DeliveryResumed {
		t.Fatalf("expected delivery only to the neighboring shell: %+v", kept.Deliveries)
	}
	waitPaneText(t, s.client, mixed.ID, agent, "resumed "+resume.Conversation)
	after, err := s.client.view(t.Context(), mixed.ID)
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("native layout changed: %+v -> %+v (%v)", before, after, err)
	}
}

func TestNonShellRestorePrivateServer(t *testing.T) {
	requireLoginShell(t)
	s, mixed, _, resume := mixedFixture(t, false)
	dir := filepath.Join(s.root, "saved")
	agent := snapshot.SourceID(mixed.Windows[0].Blocks[0])
	files := snapshot.SourceID(mixed.Windows[0].Blocks[1])
	saved, err := s.client.Save(t.Context(), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	s.stop(t)
	s.start(t)
	rebuilt, err := s.client.RestoreSaved(t.Context(), dir, saved.Generation)
	if err != nil || rebuilt.Native != 0 || rebuilt.Outcome != "complete" {
		t.Fatalf("rebuild: %+v %v", rebuilt, err)
	}
	compareRestored(t, s.client, saved, rebuilt.IDMap)
	session := rebuilt.IDMap[snapshot.SourceID(mixed.ID)]
	waitPaneText(t, s.client, session, rebuilt.IDMap[agent], "resumed "+resume.Conversation)
	text := paneText(t, s.client, session, rebuilt.IDMap[files])
	if strings.Contains(text, resume.Conversation) || strings.Contains(text, "stale-command") {
		t.Fatal("replacement shell received saved input")
	}
}

func TestUnknownPlacement(t *testing.T) {
	for _, tc := range []struct{ name, placement, diagnostic string }{
		{"short", "parked", "parked"},
		{"long", strings.Repeat("x", snapshot.MaxUnsupportedReasonBytes), "bytes omitted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, root := raceClient(t, "0", "0", "EXTRA_PLACEMENT="+tc.placement)
			saved, report, err := client.Capture(t.Context(), []snapshot.LiveID{"session"})
			if err != nil || len(report.Unsupported) != 1 {
				t.Fatalf("capture: %+v %v", report, err)
			}
			entry := report.Unsupported[0]
			if entry.Kind != "detached" || entry.WindowID != "" ||
				!slices.Equal(entry.BlockIDs, []snapshot.SourceID{"new"}) ||
				!strings.Contains(entry.Reason, tc.diagnostic) || countLines(t, root, "pwd.calls") != 1 {
				t.Fatalf("unfamiliar placement: %+v", entry)
			}
			_, err = openState(t).Publish(state.Envelope{
				CapturedAt: time.Now(), HostID: "host", InstanceID: "instance",
				RexVersion: "version", Commit: "commit", Snapshot: saved, Report: &report,
			}, false)
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCaptureStillRefusesContradictoryLayouts(t *testing.T) {
	for _, tc := range []struct {
		name, old, replacement string
		race                   bool
	}{
		{"missing leaf", `"layout":{"block_id":"block"}`, `"layout":{"block_id":"missing"}`, false},
		{"unknown placement in view", `"placement":"placed"`, `"placement":"parked"`, true},
		{"detached with window", `"placement":"placed"`, `"placement":"detached"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			script := strings.ReplaceAll(raceRexScript, tc.old, tc.replacement)
			client := scriptClient(t, script, "ROOT="+root, "RACES=0", "GONES=0")
			_, _, err := client.Capture(t.Context(), []snapshot.LiveID{"session"})
			if err == nil || errors.Is(err, errViewRaced) != tc.race ||
				countLines(t, root, "pwd.calls") != 0 {
				t.Fatalf("unexpected result: %v", err)
			}
		})
	}
}

func TestNonShellDoesNotCaptureWorkloads(t *testing.T) {
	store := openState(t)
	resume := commandReceipt(1, "claude", "echo")
	id := snapshot.SourceID(resume.BlockID)
	e := scrollbackEnvelope(id)
	resume.SessionID = string(e.Snapshot.Sessions[0].ID)
	e.Report.Unsupported = []snapshot.Unsupported{{
		SessionID: e.Snapshot.Sessions[0].ID, WindowID: "window", LayerID: "layer",
		Kind: "tiled", BlockIDs: []snapshot.SourceID{id}, Flavor: filesystemFlavor,
		Reason: "rebuild as shell",
	}}
	if err := store.SetReceipt(e.HostID, resume); err != nil {
		t.Fatal(err)
	}
	kept, err := attachReceipts(store, &e)
	if err != nil || len(kept) != 1 || e.Snapshot.Blocks()[0].AgentResume != nil {
		t.Fatalf("unexpected receipt handling: %+v %v", kept, err)
	}
	writeForeground(t, store.Dir(), id, "stale-command", time.Minute)
	if live, _ := attachForeground(store, &e); !live[id] || e.Snapshot.Blocks()[0].Foreground != "" {
		t.Fatalf("unexpected foreground capture: %+v", e.Snapshot.Blocks()[0])
	}
	client := Client{Keychain: keychaintest.New(t, ScrollbackKeychainService).Store}
	if err := client.captureScrollback(t.Context(), store, &e); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(), "scrollback")); !os.IsNotExist(err) {
		t.Fatalf("provisioned scrollback for a non-shell: %v", err)
	}
}
