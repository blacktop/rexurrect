package rex

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/blacktop/rexurrect/internal/snapshot"
)

// raceRexScript is a fake rex client whose session.list_blocks lists an extra
// placed block that session.view did not have, as when an app opens a pane
// between the two calls. RACES says how many list_blocks answers include it
// before Rex becomes consistent again.
const raceRexScript = `
if [ "$1" != --server ] || [ "$2" != unix:///private/tmp/rex-client-test-unused ] || [ "$3" != --autostart=false ]; then exit 2; fi
method=$8
case "$method" in
  session.view) printf '%s\n' '{"session_id":"session","revision":1,"label":"saved","active_window_id":"window","windows":[{"window_id":"window","label":"shell","focused_block_id":"block","layers":[{"layer_id":"layer","kind":"tiled","layout":{"block_id":"block"},"blocks":[{"block_id":"block","label":"terminal","flavor":"com.superlogical.terminal.shell"}]}]}]}' ;;
  session.list_blocks)
    n=$(/bin/cat "$ROOT/n" 2>/dev/null || printf 0)
    printf '%s\n' $((n + 1)) > "$ROOT/n"
    extra=
    if [ "$n" -lt "$RACES" ]; then extra=',{"block_id":"new","label":"terminal","flavor":"com.superlogical.terminal.shell","placement":"placed","window_id":"window"}'; fi
    printf '{"blocks":[{"block_id":"block","label":"terminal","flavor":"com.superlogical.terminal.shell","placement":"placed","window_id":"window"}%s]}\n' "$extra" ;;
  com.superlogical.terminal.pwd) /bin/cat "$ROOT/pwd.json" ;;
  com.superlogical.terminal.process) /bin/cat "$ROOT/process.json" ;;
  *) printf 'unexpected method: %s\n' "$method" >&2; exit 1 ;;
esac
`

func TestCaptureRetriesWhenBlockAppearsBetweenViewAndList(t *testing.T) {
	for _, tc := range []struct {
		name      string
		races     string
		wantErr   bool
		wantCalls int
	}{
		{name: "recovers on the next attempt", races: "1", wantCalls: 2},
		{name: "gives up when it never settles", races: "99", wantErr: true, wantCalls: captureAttempts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := snapshot.CanonicalCWD(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			writeLiveCWDResponses(t, root, root, "", "")
			c := scriptClient(t, raceRexScript, "ROOT="+root, "RACES="+tc.races)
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
			raw, err := os.ReadFile(filepath.Join(root, "n"))
			if err != nil {
				t.Fatal(err)
			}
			calls, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				t.Fatal(err)
			}
			if calls != tc.wantCalls {
				t.Errorf("Capture(session) called session.list_blocks %d times, want %d", calls, tc.wantCalls)
			}
		})
	}
}
