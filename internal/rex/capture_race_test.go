package rex

import (
	"strings"
	"testing"

	"github.com/blacktop/rexurrect/internal/snapshot"
)

// session.list_blocks lists an extra placed block that session.view did not
// have, as when an app opens a pane between the two calls. RACES says how many
// list_blocks answers include it before Rex becomes consistent again.
const raceRexScript = `
if [ "$1" != --server ] || [ "$2" != unix:///private/tmp/rex-client-test-unused ] || [ "$3" != --autostart=false ]; then exit 2; fi
method=$8
if [ "$6" = whoami ]; then method=whoami; fi
case "$method" in
  whoami) printf '%s\n' '{"host_id":"host","instance_id":"instance","rex_version":"version"}' ;;
  server.version) printf '%s\n' '{"rex_version":"version","commit":"commit"}' ;;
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
		name, races string
		wantErr     bool
	}{
		{"recovers on the next attempt", "1", false},
		{"gives up when it never settles", "99", true},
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
				if err == nil || !strings.Contains(err.Error(), "placed block new missing from session.view") {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(saved.Sessions) != 1 || len(saved.Sessions[0].Blocks()) != 1 {
				t.Fatalf("saved %+v", saved)
			}
		})
	}
}
