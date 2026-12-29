package devicetunnel

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/misakano7545/capy2api-panel/internal/config"
	"github.com/misakano7545/capy2api-panel/internal/store"
)

func TestResolveInPaths(t *testing.T) {
	base := t.TempDir()
	absBase, err := filepath.Abs(base)
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	if realBase, err := filepath.EvalSymlinks(absBase); err == nil {
		absBase = realBase
	}

	t.Run("valid nested non-existent path", func(t *testing.T) {
		got, err := resolveIn(base, filepath.Join("a", "b", "c.txt"))
		if err != nil {
			t.Fatalf("resolveIn valid nested path failed: %v", err)
		}
		want := filepath.Join(absBase, "a", "b", "c.txt")
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("path traversal rejected", func(t *testing.T) {
		for _, p := range []string{"../escape.txt", filepath.Join("a", "..", "..", "escape.txt")} {
			if got, err := resolveIn(base, p); err == nil {
				t.Fatalf("expected traversal %q to fail, got %q", p, got)
			}
		}
	})

	t.Run("escaping parent symlink rejected for non-existent target", func(t *testing.T) {
		outside := t.TempDir()
		link := filepath.Join(base, "escape")
		if err := os.Symlink(outside, link); err != nil {
			t.Skipf("symlink creation unavailable on this host: %v", err)
		}
		if got, err := resolveIn(base, filepath.Join("escape", "newdir", "newfile.txt")); err == nil {
			t.Fatalf("expected write through escaping parent symlink to fail, got %q", got)
		}
		dangling := filepath.Join(base, "dangling")
		if err := os.Symlink(filepath.Join(outside, "nonexistent.txt"), dangling); err != nil {
			t.Skipf("dangling symlink creation unavailable: %v", err)
		}
		if got, err := resolveIn(base, "dangling"); err == nil {
			t.Fatalf("expected dangling symlink escaping workspace to fail, got %q", got)
		}
	})
}

func TestVolumeProbeResolvesRelativeToWorktreeBase(t *testing.T) {
	base := t.TempDir()
	subDir := filepath.Join(base, "sub", "data")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	rt := New(Options{WorktreeBase: base})
	resp := rt.volumeProbe(map[string]any{
		"mounts": []any{
			map[string]any{"mountPath": filepath.Join("sub", "data")},
			map[string]any{"mountPath": "does-not-exist"},
			map[string]any{"mountPath": "../escape"},
		},
	})
	if resp["status"] != "succeeded" {
		t.Fatalf("unexpected status: %v", resp)
	}
	result := resp["result"].(map[string]any)
	mounts := result["mounts"].([]map[string]any)
	if len(mounts) != 3 {
		t.Fatalf("expected 3 mounts, got %d", len(mounts))
	}
	if mounts[0]["exists"] != true {
		t.Fatalf("expected relative existing mount to report exists=true, got %v", mounts[0])
	}
	if mounts[1]["exists"] != false {
		t.Fatalf("expected missing mount to report exists=false, got %v", mounts[1])
	}
	if mounts[2]["exists"] != false {
		t.Fatalf("expected escaping mount to report exists=false, got %v", mounts[2])
	}
}

func TestLimitedBufferCapsAt1MiB(t *testing.T) {
	b := &limitedBuffer{}
	chunk := bytes.Repeat([]byte("a"), 64*1024)
	for i := 0; i < 32; i++ { // 2 MiB total
		n, err := b.Write(chunk)
		if err != nil {
			t.Fatalf("chunk %d: unexpected write error: %v", i, err)
		}
		if n != len(chunk) {
			t.Fatalf("chunk %d: short write %d != %d", i, n, len(chunk))
		}
	}
	if !b.truncated {
		t.Fatalf("expected buffer to be marked truncated")
	}
	if b.buf.Len() != maxBashOutputBytes {
		t.Fatalf("buffered bytes = %d, want %d", b.buf.Len(), maxBashOutputBytes)
	}
	out := b.String()
	const suffix = "\n… (output truncated)"
	if !strings.HasSuffix(out, suffix) {
		t.Fatalf("expected output to end with truncation suffix")
	}
	if len(out) != maxBashOutputBytes+len(suffix) {
		t.Fatalf("output len = %d, want %d", len(out), maxBashOutputBytes+len(suffix))
	}

	small := &limitedBuffer{}
	if n, err := small.Write([]byte("hello")); err != nil || n != 5 {
		t.Fatalf("small write failed: n=%d err=%v", n, err)
	}
	if small.String() != "hello" {
		t.Fatalf("small output = %q, want %q", small.String(), "hello")
	}
}

func TestSetOfflineAndSignalReadyConcurrent(t *testing.T) {
	rt := New(Options{DeviceID: "dev-1", Token: "tok-1"})
	const workers = 8
	const iters = 200

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				rt.signalReady()
			}
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				rt.setOffline(errors.New("disconnect"))
			}
		}()
	}
	wg.Wait()

	// Verify fresh cycle after concurrent churn still signals cleanly once.
	rt.setOffline(errors.New("reset"))
	rt.mu.Lock()
	ch := rt.readyCh
	rt.mu.Unlock()
	rt.signalReady()
	rt.signalReady() // must not panic on second call
	select {
	case <-ch:
	default:
		t.Fatalf("expected readyCh to be closed after signalReady")
	}
}

func TestDeviceOSAndArchUseRuntime(t *testing.T) {
	t.Setenv("GOARCH", "bogus-env-arch")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m := NewManager(config.Defaults())
	m.startOne(ctx, &store.Account{UID: "test"})
	defer m.Stop()
	opts := m.runtimes["test"].opts
	if got := opts.OS; got != runtime.GOOS {
		t.Fatalf("device OS = %q, want %q", got, runtime.GOOS)
	}
	wantArch := runtime.GOARCH
	switch runtime.GOARCH {
	case "amd64":
		wantArch = "x86_64"
	case "arm64":
		wantArch = "arm64"
	case "386":
		wantArch = "x86"
	}
	if got := opts.Arch; got != wantArch {
		t.Fatalf("device arch = %q, want %q", got, wantArch)
	}
}

func TestWorkspaceFiles(t *testing.T) {
	base := filepath.Join(t.TempDir(), "workspace")
	rt := New(Options{WorktreeBase: base})
	name := filepath.Join("sub", "note.txt")
	must := func(resp map[string]any) map[string]any {
		t.Helper()
		if resp["status"] != "succeeded" {
			t.Fatal(resp)
		}
		return resp["result"].(map[string]any)
	}

	got := must(rt.fileReadHandler(map[string]any{"path": name}, base))
	if got["kind"] != "missing" {
		t.Fatal(got)
	}
	full := filepath.Join(base, name)
	got = must(rt.writeHandler(map[string]any{"path": name, "content": "first line"}, base))
	if got["path"] != full {
		t.Fatal(got)
	}
	got = must(rt.editHandler(map[string]any{"path": full, "oldString": "first", "newString": "next"}, base))
	if got["occurrences"] != 1 {
		t.Fatal(got)
	}
	got = must(rt.readHandler(map[string]any{"path": name}, base))
	if got["content"] != "next line" {
		t.Fatal(got)
	}
	got = must(rt.fileReadHandler(map[string]any{"path": name}, base))
	if got["content"].(map[string]string)["text"] != "next line" {
		t.Fatal(got)
	}
	got = must(rt.fileWriteHandler(map[string]any{"path": name, "baseSha": got["sha"], "content": "final"}, base))
	if got["kind"] != "written" {
		t.Fatal(got)
	}
	data, err := os.ReadFile(full)
	if err != nil || string(data) != "final" {
		t.Fatalf("got %q: %v", data, err)
	}
	for _, handler := range []func(map[string]any, string) map[string]any{
		rt.readHandler, rt.writeHandler, rt.editHandler, rt.fileReadHandler, rt.fileWriteHandler,
	} {
		if result := handler(map[string]any{"path": "../not-in-workspace"}, base); result["status"] != "failed" {
			t.Fatal(result)
		}
	}
}

func TestResolveInCanonicalPath(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("data", filepath.Join(base, "alias")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	resolvedBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	got, err := resolveIn(base, filepath.Join("alias", "new.txt"))
	if err != nil || got != filepath.Join(resolvedBase, "data", "new.txt") {
		t.Fatalf("got %q: %v", got, err)
	}
}

func TestRunClearsStateOnCancel(t *testing.T) {
	rt := New(Options{})
	rt.online = true
	rt.signalReady()
	rt.streams[1] = &stream{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := rt.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
	if rt.Online() || rt.LastError() != "" || len(rt.streams) != 0 {
		t.Fatal("stale state after cancellation")
	}
	select {
	case <-rt.readyCh:
		t.Fatal("stale ready signal")
	default:
	}
}
