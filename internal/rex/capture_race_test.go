package rex

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/blacktop/rexurrect/internal/snapshot"
)

// raceRexScript is a fake rex client whose view and block list disagree for
// a while, as when an app opens or closes a pane between the two calls. The
// first RACES list_blocks answers include an extra placed block that
// session.view did not have; the first GONES session.view answers include a
// block that list_blocks no longer has. Rex is consistent afterwards. When
// DUPLAYER is set, every view adds a floating layer that claims the tiled
// block again. Every pwd call is logged so tests can see whether a raced
// attempt read any cwd.
const raceRexScript = `
if [ "$1" != --server ] || [ "$2" != unix:///private/tmp/rex-client-test-unused ] || [ "$3" != --autostart=false ]; then exit 2; fi
method=$8
n=$(/bin/cat "$ROOT/n" 2>/dev/null || printf 0)
case "$method" in
  session.view)
    extra= layer=
    if [ "$n" -lt "$GONES" ]; then extra=',{"block_id":"gone","label":"terminal","flavor":"com.superlogical.terminal.shell"}'; fi
    if [ -n "$DUPLAYER" ]; then layer=',{"layer_id":"float","kind":"floating","blocks":[{"block_id":"block","label":"terminal","flavor":"com.superlogical.terminal.shell"}]}'; fi
    printf '{"session_id":"session","revision":1,"label":"saved","active_window_id":"window","windows":[{"window_id":"window","label":"shell","focused_block_id":"block","layers":[{"layer_id":"layer","kind":"tiled","layout":{"block_id":"block"},"blocks":[{"block_id":"block","label":"terminal","flavor":"com.superlogical.terminal.shell"}%s]}%s]}]}\n' "$extra" "$layer" ;;
  session.list_blocks)
    printf '%s\n' $((n + 1)) > "$ROOT/n"; printf 'x\n' >> "$ROOT/list.calls"
    extra=
    if [ "$n" -lt "$RACES" ]; then extra=',{"block_id":"new","label":"terminal","flavor":"com.superlogical.terminal.shell","placement":"placed","window_id":"window"}'; fi
    if [ -n "$EXTRA_PLACEMENT" ]; then
      extra=',{"block_id":"new","flavor":"plugin",
        "placement":"'"$EXTRA_PLACEMENT"'","window_id":"window"}'
    fi
    printf '{"blocks":[{"block_id":"block","label":"terminal","flavor":"com.superlogical.terminal.shell","placement":"placed","window_id":"window"}%s]}\n' "$extra" ;;
  com.superlogical.terminal.pwd) printf 'x\n' >> "$ROOT/pwd.calls"; /bin/cat "$ROOT/pwd.json" ;;
  com.superlogical.terminal.process) /bin/cat "$ROOT/process.json" ;;
  *) printf 'unexpected method: %s\n' "$method" >&2; exit 1 ;;
esac
`

func raceClient(t *testing.T, races, gones string, env ...string) (Client, string) {
	t.Helper()
	root, err := snapshot.CanonicalCWD(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeLiveCWDResponses(t, root, "file://"+root, "", "")
	return scriptClient(t, raceRexScript, append([]string{"ROOT=" + root, "RACES=" + races, "GONES=" + gones}, env...)...), root
}

// countLines reports how many lines name holds in root; a missing file is zero.
func countLines(t *testing.T, root, name string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, name))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(strings.Fields(string(raw)))
}

func TestCaptureRetriesWhenViewAndListDisagree(t *testing.T) {
	for _, tc := range []struct {
		name          string
		races, gones  string
		wantErr       bool
		wantListCalls int
		wantPWDCalls  int
	}{
		{name: "extra placed block recovers", races: "1", gones: "0", wantListCalls: 2, wantPWDCalls: 1},
		{name: "extra placed block never settles", races: "99", gones: "0", wantErr: true, wantListCalls: captureAttempts},
		{name: "pane closed between the calls recovers", races: "0", gones: "2", wantListCalls: 3, wantPWDCalls: 1},
		{name: "pane closed between the calls never settles", races: "0", gones: "99", wantErr: true, wantListCalls: captureAttempts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, root := raceClient(t, tc.races, tc.gones)
			saved, _, err := c.Capture(t.Context(), []snapshot.LiveID{"session"})
			if tc.wantErr {
				if !errors.Is(err, errViewRaced) {
					t.Errorf("Capture(session) error = %v, want errViewRaced", err)
				}
			} else if err != nil {
				t.Errorf("Capture(session) error = %v, want nil", err)
			} else if len(saved.Sessions) != 1 || len(saved.Sessions[0].Blocks()) != 1 {
				t.Errorf("Capture(session) = %+v, want one session with one block", saved)
			}
			if got := countLines(t, root, "list.calls"); got != tc.wantListCalls {
				t.Errorf("Capture(session) called session.list_blocks %d times, want %d", got, tc.wantListCalls)
			}
			// A raced attempt must be rejected before any pane's cwd is read.
			if got := countLines(t, root, "pwd.calls"); got != tc.wantPWDCalls {
				t.Errorf("Capture(session) read %d pane cwds, want %d", got, tc.wantPWDCalls)
			}
		})
	}
}

// A block claimed by two layers of one window is a malformed view, not a race
// between the two calls, so Capture refuses it at once and reads no cwd.
func TestCaptureRefusesBlockInTwoLayers(t *testing.T) {
	c, root := raceClient(t, "0", "0", "DUPLAYER=1")
	_, _, err := c.Capture(t.Context(), []snapshot.LiveID{"session"})
	if err == nil || errors.Is(err, errViewRaced) || !strings.Contains(err.Error(), "block block appears twice in session.view") {
		t.Fatalf("Capture(session) error = %v, want a refusal of the twice-claimed block", err)
	}
	if got := countLines(t, root, "list.calls"); got != 1 {
		t.Errorf("Capture(session) called session.list_blocks %d times, want 1", got)
	}
	if got := countLines(t, root, "pwd.calls"); got != 0 {
		t.Errorf("Capture(session) read %d pane cwds, want 0", got)
	}
}

// Rex adds restored panes in the background, so awaitNative keeps polling
// through a Capture that never settles within one call.
func TestAwaitNativeKeepsPollingWhileViewRaces(t *testing.T) {
	c, _ := raceClient(t, strconv.Itoa(captureAttempts+1), "0")
	session := snapshot.Session{ID: "session", Label: "saved", ActiveWindow: "window", Windows: []snapshot.Window{{ID: "window", LayerID: "layer", Focus: "block", Layout: snapshot.Node{Block: &snapshot.Block{ID: "block", CWD: "/"}}}}}
	ctx, cancel := context.WithTimeout(t.Context(), 3*nativeSettle+5*time.Second)
	defer cancel()
	ids, _, err := c.awaitNative(ctx, session, nil)
	if err != nil || !maps.Equal(ids, snapshot.IDMap{"session": "session", "window": "window", "layer": "layer", "block": "block"}) {
		t.Fatalf("awaitNative(session) = %v, %v; want the live IDs after the race clears", ids, err)
	}
}
