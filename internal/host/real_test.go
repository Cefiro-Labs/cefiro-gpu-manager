package host

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestWholeMap(t *testing.T) {
	for s, want := range map[string]bool{"         0          0 4294967295\n": true, "         0       1000          1\n         1     100000      65536\n": false, "0 100000 65536": false} {
		if wholeMap(s) != want {
			t.Errorf("%q", s)
		}
	}
}

func TestRunFollowsACommandThatMustFinish(t *testing.T) {
	r := NewReal("")
	var lines []string
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // it must not even notice
	res, err := r.Run(ctx, Cmd{Name: "sh", Args: []string{"-c", `printf 'a\rb\r'; sleep 0.3; echo c; echo bad >&2; exit 3`}, MustFinish: true,
		OnLine: func(l string) { lines = append(lines, l) }})
	if err != nil || res.Code != 3 || res.Stdout != "a\rb\rc\n" || res.Stderr != "bad\n" {
		t.Fatalf("%+v %v", res, err)
	}
	if got := strings.Join(lines, " "); got != "a b c bad" {
		t.Errorf("lines: %q", got)
	}
}

func TestRunLeavesItRunning(t *testing.T) {
	proof := t.TempDir() + "/done"
	_, err := NewReal("").Run(t.Context(), Cmd{Name: "sh", Args: []string{"-c", "echo x; sleep 1; echo y; touch " + proof}, MustFinish: true, Timeout: 100 * time.Millisecond})
	if !errors.Is(err, ErrLeftRunning) {
		t.Fatalf("got %v", err)
	}
	for range 40 {
		if _, err := os.Stat(proof); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error("the command did not survive")
}

// With somebody to tell, it waits past the time limit until the command ends.
func TestRunWaitsPastTheLimit(t *testing.T) {
	late := 0
	res, err := NewReal("").Run(t.Context(), Cmd{Name: "sh", Args: []string{"-c", "sleep 0.6; echo end; exit 3"}, MustFinish: true, Timeout: 100 * time.Millisecond,
		OnLate: func() { late++ }})
	if err != nil || res.Code != 3 || res.Stdout != "end\n" || late != 1 {
		t.Fatalf("%+v %v, told %d times", res, err, late)
	}
}

func TestRunKillsTheRest(t *testing.T) {
	start := time.Now()
	_, err := NewReal("").Run(t.Context(), Cmd{Name: "sleep", Args: []string{"30"}, Timeout: 100 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
		t.Fatalf("got %v after %s", err, time.Since(start))
	}
}
