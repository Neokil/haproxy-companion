package historyfile

import (
	"os"
	"reflect"
	"testing"

	"github.com/Neokil/haproxy-companion/internal/domain/traffic"
)

const minute = 29_000_000

func frame(minute int64, up uint64) traffic.Frame {
	return traffic.Frame{Minute: minute, Metrics: map[string]traffic.Metric{"web": {Up: up, Down: 2, Peak: 3}}}
}

func open(t *testing.T, frames ...traffic.Frame) *Repository {
	t.Helper()
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range frames {
		if err := r.Append(f); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func load(t *testing.T, r *Repository) (out []traffic.Frame) {
	t.Helper()
	if err := r.Load(0, func(f traffic.Frame) { out = append(out, f) }); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRepairsIncompleteTailOnly(t *testing.T) {
	want := []traffic.Frame{frame(minute, 1), frame(minute+1, 2)}
	r := open(t, append(want, frame(minute+2, 3))...)
	raw, _ := os.ReadFile(r.file(minute))
	_ = os.WriteFile(r.file(minute), raw[:len(raw)-5], 0o600)
	if got := load(t, r); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	if st, _ := os.Stat(r.file(minute)); st.Size() != int64(len(raw)/3*2) {
		t.Errorf("file not repaired: %d of %d", st.Size(), len(raw))
	}
	raw[20] ^= 1
	_ = os.WriteFile(r.file(minute), raw, 0o600)
	if r.Load(0, func(traffic.Frame) {}) == nil {
		t.Error("damaged data must be reported, not dropped")
	}
}

func TestImportDoesNotCountTwice(t *testing.T) {
	old := open(t, frame(minute, 10), frame(minute+1, 10), frame(minute+1, 5))
	now := open(t, frame(minute+1, 14), frame(minute+2, 7), frame(minute+1440, 8))
	want := []traffic.Frame{frame(minute, 10), frame(minute+1, 15), frame(minute+2, 7), frame(minute+1440, 8)}
	want[1].Metrics["web"] = traffic.Metric{Up: 15, Down: 4, Peak: 3}
	for range 2 { // repeating it changes nothing
		if _, err := now.Import(old.dir, 0); err != nil {
			t.Fatal(err)
		}
		if got := load(t, now); !reflect.DeepEqual(got, want) {
			t.Errorf("got %v", got)
		}
	}
	if len(load(t, old)) != 3 {
		t.Error("the source was changed")
	}
	if _, err := now.Import(old.dir+"/missing", 0); err == nil {
		t.Error("expected an error for a missing source")
	}
}

func TestPrune(t *testing.T) {
	r := open(t, frame(minute, 1), frame(minute+2880, 2))
	if err := r.Prune(minute + 2880); err != nil {
		t.Fatal(err)
	}
	if got := load(t, r); len(got) != 1 || got[0].Minute != minute+2880 {
		t.Errorf("got %v", got)
	}
}
