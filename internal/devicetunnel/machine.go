package devicetunnel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Machine RPC dispatch and handlers.
//
// The agent asks the device to do things; this file is what answers. Every
// handler is sandboxed to WorktreeBase except bash, which by nature is not —
// which is why it is opt-in (Options.AllowBash) and documented as such.

// invocation is the request body on /v1/invocations.
type invocation struct {
	Handler string         `json:"handler"`
	Params  map[string]any `json:"params"`
}

// ok and fail build the outcome envelope Capy expects.
func ok(result any) map[string]any {
	return map[string]any{"status": "succeeded", "result": result}
}

func fail(code, msg string) map[string]any {
	return map[string]any{
		"status": "failed",
		"error":  map[string]string{"code": code, "message": msg},
	}
}

// fileFailure mirrors the error vocabulary Capy's agent understands.
func fileFailure(err error) map[string]any {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fail("MachineServer.FileError", "not-found: "+err.Error())
	case errors.Is(err, os.ErrPermission):
		return fail("MachineServer.FileError", "permission-denied: "+err.Error())
	}
	return fail("MachineServer.FileError", err.Error())
}

// resolveIn joins p onto base and refuses anything that escapes it.
//
// Without this a handler would happily read or overwrite files anywhere the
// service user can reach, on a machine that is answering prompts from a remote
// agent.
func resolveIn(base, p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("path is required")
	}
	root, err := filepath.Abs(base)
	if err != nil {
		return "", err
	}
	resolvedRoot, err := resolveExistingAncestor(root, 0)
	if err != nil {
		return "", err
	}
	target := p
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	target, err = filepath.Abs(target)
	if err != nil {
		return "", err
	}
	// Resolve symlinks on target (or its nearest existing ancestor when target
	// does not yet exist) so a parent symlink cannot escape the workspace.
	resolvedTarget, err := resolveExistingAncestor(target, 0)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(resolvedRoot, resolvedTarget)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("path outside workspace: %s", p)
	}
	return resolvedTarget, nil
}

// resolveExistingAncestor resolves symlinks even when the final path does not exist.
func resolveExistingAncestor(path string, depth int) (string, error) {
	if depth > 40 {
		return "", fmt.Errorf("too many symlink levels: %s", path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return resolved, err
	}
	parent := filepath.Dir(path)
	if parent == path {
		return "", err
	}
	parent, err = resolveExistingAncestor(parent, depth)
	if err != nil {
		return "", err
	}
	name := filepath.Join(parent, filepath.Base(path))
	fi, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return name, nil
	}
	if err != nil {
		return "", err
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return name, nil
	}
	target, err := os.Readlink(name)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(parent, target)
	}
	return resolveExistingAncestor(target, depth+1)
}

// workspaceName accepts the protocol's absolute or relative path and returns
// a local name. The os.Root operation itself enforces symlink containment.
func workspaceName(base, p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("path is required")
	}
	if filepath.IsAbs(p) {
		abs, err := filepath.Abs(base)
		if err != nil {
			return "", err
		}
		p, err = filepath.Rel(abs, p)
		if err != nil {
			return "", err
		}
	}
	if !filepath.IsLocal(p) {
		return "", fmt.Errorf("path outside workspace: %s", p)
	}
	return filepath.Clean(p), nil
}

// Writes can create a new account's configured workspace, never a root
// chosen by the RPC. Absolute response paths remain as before.
func openWorkspace(base string, create bool) (*os.Root, error) {
	abs, err := filepath.Abs(base)
	if err != nil {
		return nil, err
	}
	if create {
		if err := os.MkdirAll(abs, 0o755); err != nil {
			return nil, err
		}
	}
	return os.OpenRoot(abs)
}

func str(params map[string]any, key string) string {
	if v, ok := params[key].(string); ok {
		return v
	}
	return ""
}

func num(params map[string]any, key string, def float64) float64 {
	switch v := params[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	}
	return def
}

// dispatch answers one machine RPC.
func (r *Runtime) dispatch(ctx context.Context, st *stream) map[string]any {
	// Only invocations carry work; anything else gets a benign success so the
	// agent does not stall waiting for a reply.
	if !strings.HasPrefix(st.path, "/v1/invocations") {
		if strings.HasPrefix(st.path, "/v1/git/capture") {
			return ok(map[string]any{"repos": []any{}})
		}
		return ok(map[string]any{"kind": "ignored", "path": st.path})
	}

	var inv invocation
	if len(st.body) > 0 {
		if err := json.Unmarshal(st.body, &inv); err != nil {
			return fail("MachineServer.Invalid", "cannot parse invocation: "+err.Error())
		}
	}
	base := r.opts.WorktreeBase
	switch inv.Handler {
	case "worktree_ensure":
		return r.worktreeEnsure(inv.Params)
	case "worktree_list":
		return r.worktreeList(inv.Params)
	case "volume_landed":
		return r.volumeLanded(inv.Params)
	case "volume_probe":
		return r.volumeProbe(inv.Params)
	case "bash":
		return r.bashHandler(ctx, inv.Params, base)
	case "bash_output":
		// We run commands to completion, so there is never a live handle.
		return ok(map[string]any{"kind": "not-running"})
	case "read":
		return r.readHandler(inv.Params, base)
	case "write":
		return r.writeHandler(inv.Params, base)
	case "edit":
		return r.editHandler(inv.Params, base)
	case "file_read":
		return r.fileReadHandler(inv.Params, base)
	case "file_write":
		return r.fileWriteHandler(inv.Params, base)
	}
	return fail("MachineServer.Unavailable", "unsupported handler: "+inv.Handler)
}

func (r *Runtime) worktreeEnsure(params map[string]any) map[string]any {
	root := str(params, "root")
	if root == "" {
		return ok(map[string]any{"root": "", "created": false, "checkouts": []any{}})
	}
	name, err := workspaceName(r.opts.WorktreeBase, root)
	if err != nil {
		return fail("MachineServer.Refused", err.Error())
	}
	ws, err := openWorkspace(r.opts.WorktreeBase, true)
	if err != nil {
		return fileFailure(err)
	}
	defer ws.Close()
	resolved := filepath.Join(ws.Name(), name)
	_, statErr := ws.Stat(name)
	created := errors.Is(statErr, os.ErrNotExist)
	if statErr != nil && !created {
		return fileFailure(statErr)
	}
	if err := ws.MkdirAll(name, 0o755); err != nil {
		return fileFailure(err)
	}
	r.mu.Lock()
	r.worktrees[resolved] = worktreeRecord{root: resolved, createdJamID: str(params, "createdJamId")}
	r.mu.Unlock()
	return ok(map[string]any{"root": resolved, "created": created, "checkouts": []any{}})
}

func (r *Runtime) worktreeList(params map[string]any) map[string]any {
	roots, rootsFiltered := stringSet(params["roots"])
	activeRoots, _ := stringSet(params["activeRoots"])
	dirty := true
	if v, ok := params["dirty"].(bool); ok {
		dirty = v
	}

	r.mu.Lock()
	known := make(map[string]worktreeRecord, len(r.worktrees))
	for k, v := range r.worktrees {
		known[k] = v
	}
	r.mu.Unlock()

	// Include requested roots that exist on disk even if this process did not
	// create them (for example after a restart), mirroring what the desktop
	// reports from its workspace store.
	ws, err := openWorkspace(r.opts.WorktreeBase, false)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fileFailure(err)
	}
	if ws != nil {
		defer ws.Close()
	}
	candidates := map[string]worktreeRecord{}
	for root, rec := range known {
		if rootsFiltered && !roots[root] {
			continue
		}
		candidates[root] = rec
	}
	if rootsFiltered && ws != nil {
		for root := range roots {
			if _, ok := candidates[root]; ok {
				continue
			}
			name, err := workspaceName(ws.Name(), root)
			if err != nil {
				continue
			}
			if info, statErr := ws.Stat(name); statErr == nil && info.IsDir() {
				resolved := filepath.Join(ws.Name(), name)
				candidates[resolved] = worktreeRecord{root: resolved}
			}
		}
	}

	paths := make([]string, 0, len(candidates))
	for root := range candidates {
		paths = append(paths, root)
	}
	sort.Strings(paths)
	entries := make([]map[string]any, 0, len(paths))
	for _, root := range paths {
		rec := candidates[root]
		state := "missing"
		if ws != nil {
			name, err := workspaceName(ws.Name(), root)
			if err != nil {
				return fileFailure(err)
			}
			if info, err := ws.Stat(name); err == nil && info.IsDir() {
				if activeRoots[root] {
					state = "active"
				} else {
					state = "unused"
				}
			}
		}
		entry := map[string]any{
			"root":      root,
			"state":     state,
			"commit":    "",
			"dirty":     map[string]any{"modified": 0, "untracked": 0},
			"checkouts": []any{},
		}
		if rec.createdJamID != "" {
			entry["createdJamId"] = rec.createdJamID
		}
		entries = append(entries, entry)
	}
	res := map[string]any{"kind": "worktree_list", "entries": entries}
	if !dirty {
		res["dirtySkipped"] = true
	}
	return ok(res)
}

func stringSet(v any) (map[string]bool, bool) {
	list, ok := v.([]any)
	if !ok {
		return map[string]bool{}, false
	}
	out := make(map[string]bool, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok && s != "" {
			out[s] = true
		}
	}
	return out, true
}

func (r *Runtime) volumeLanded(params map[string]any) map[string]any {
	mounts, _ := params["mounts"].([]any)
	out := make([]map[string]any, 0, len(mounts))
	for _, m := range mounts {
		mm, _ := m.(map[string]any)
		out = append(out, map[string]any{"mountPath": str(mm, "mountPath"), "current": true})
	}
	return ok(map[string]any{
		"kind": "volume_landed", "mounts": out,
		"landing": false, "checkpoints": false,
		"directories": []any{}, "unretained": []any{}, "handback": true,
	})
}

func (r *Runtime) volumeProbe(params map[string]any) map[string]any {
	mounts, _ := params["mounts"].([]any)
	out := make([]map[string]any, 0, len(mounts))
	for _, m := range mounts {
		mm, _ := m.(map[string]any)
		mp := str(mm, "mountPath")
		exists := false
		if mp != "" {
			if resolved, err := resolveIn(r.opts.WorktreeBase, mp); err == nil {
				if _, statErr := os.Stat(resolved); statErr == nil {
					exists = true
				}
			}
		}
		out = append(out, map[string]any{"mountPath": mp, "exists": exists})
	}
	return ok(map[string]any{"mounts": out})
}

// bashHandler runs a shell command.
//
// This is the sharp edge of the whole feature: the command comes from a remote
// agent and runs with this process's privileges. It is enabled only when the
// operator sets AllowBash, and even then the working directory is confined to
// the workspace so relative writes land somewhere expected.
func (r *Runtime) bashHandler(ctx context.Context, params map[string]any, base string) map[string]any {
	if !r.opts.AllowBash {
		return fail("MachineServer.Unavailable",
			"bash is disabled on this device (allow_bash is false)")
	}
	command := str(params, "command")
	if strings.TrimSpace(command) == "" {
		return fail("MachineServer.Bash", "bash command is empty")
	}
	timeout := time.Duration(num(params, "timeoutSeconds", 120)) * time.Second
	if timeout < time.Second {
		timeout = 120 * time.Second
	}
	if timeout > 10*time.Minute {
		timeout = 10 * time.Minute
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return fileFailure(err)
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	shell := "bash"
	if _, err := exec.LookPath(shell); err != nil {
		shell = "sh"
	}
	cmd := exec.CommandContext(runCtx, shell, "-lc", command)
	dir, err := resolveIn(base, ".")
	if err != nil {
		return fileFailure(err)
	}
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"PS1=", "NO_COLOR=1", "TERM=dumb",
		"LANG=C.UTF-8", "LC_ALL=C.UTF-8",
		"PAGER=cat", "GIT_PAGER=cat",
	)

	started := time.Now()
	stdout := &limitedBuffer{}
	stderr := &limitedBuffer{}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err = cmd.Run()
	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)

	exitCode := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exitCode = ee.ExitCode()
		} else if !timedOut {
			return fail("MachineServer.Bash", "cannot run command: "+err.Error())
		} else {
			exitCode = -1
		}
	}
	if timedOut {
		exitCode = -1
	}

	res := map[string]any{
		"kind":       "bash",
		"stdout":     stdout.String(),
		"stderr":     stderr.String(),
		"exitCode":   exitCode,
		"durationMs": time.Since(started).Milliseconds(),
		"timedOut":   timedOut,
		"isError":    timedOut,
	}
	if timedOut {
		res["landingNote"] = "Command timed out and was stopped."
	}
	return ok(res)
}

// maxBashOutputBytes caps captured stdout/stderr per command so a runaway
// command cannot balloon memory or exceed the websocket read limit.
const maxBashOutputBytes = 1 << 20

// limitedBuffer buffers up to limit bytes and discards excess writes while
// still returning len(p), nil so the child process does not receive EPIPE.
type limitedBuffer struct {
	buf       strings.Builder
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	rem := maxBashOutputBytes - b.buf.Len()
	if rem <= 0 {
		if len(p) > 0 {
			b.truncated = true
		}
		return len(p), nil
	}
	if len(p) > rem {
		b.buf.Write(p[:rem])
		b.truncated = true
		return len(p), nil
	}
	b.buf.Write(p)
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	if b.truncated {
		return b.buf.String() + "\n… (output truncated)"
	}
	return b.buf.String()
}

func (r *Runtime) readHandler(params map[string]any, base string) map[string]any {
	file, err := workspaceName(base, str(params, "path"))
	if err != nil {
		return fail("MachineServer.Refused", err.Error())
	}
	root, err := openWorkspace(base, false)
	if err != nil {
		return fileFailure(err)
	}
	defer root.Close()
	b, err := root.ReadFile(file)
	if err != nil {
		return fileFailure(err)
	}
	text := string(b)
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	offset := int(num(params, "offset", 1))
	if offset < 1 {
		offset = 1
	}
	limit := int(num(params, "limit", 2000))
	if limit < 1 {
		limit = 1
	}
	if limit > 10000 {
		limit = 10000
	}
	start := offset - 1
	if start > len(lines) {
		start = len(lines)
	}
	end := start + limit
	if end > len(lines) || end < start {
		end = len(lines)
	}
	content := strings.Join(lines[start:end], "\n")
	return ok(map[string]any{
		"kind": "read", "content": content, "offset": offset,
		"totalLines": len(lines), "isError": false,
	})
}

func (r *Runtime) writeHandler(params map[string]any, base string) map[string]any {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	file, err := workspaceName(base, str(params, "path"))
	if err != nil {
		return fail("MachineServer.Refused", err.Error())
	}
	root, err := openWorkspace(base, true)
	if err != nil {
		return fileFailure(err)
	}
	defer root.Close()
	content := str(params, "content")
	additional := int64(len(content))
	if info, serr := root.Stat(file); serr == nil {
		additional -= info.Size()
	} else if !errors.Is(serr, os.ErrNotExist) {
		return fileFailure(serr)
	}
	if additional > 0 {
		if err := r.checkQuota(additional); err != nil {
			return fail("MachineServer.QuotaExceeded", err.Error())
		}
	}
	if err := root.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return fileFailure(err)
	}
	if err := root.WriteFile(file, []byte(content), 0o644); err != nil {
		return fileFailure(err)
	}
	return ok(map[string]any{
		"kind": "write", "path": filepath.Join(root.Name(), file), "bytes": len(content), "isError": false,
	})
}

func (r *Runtime) editHandler(params map[string]any, base string) map[string]any {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	file, err := workspaceName(base, str(params, "path"))
	if err != nil {
		return fail("MachineServer.Refused", err.Error())
	}
	root, err := openWorkspace(base, false)
	if err != nil {
		return fileFailure(err)
	}
	defer root.Close()
	oldStr := str(params, "oldString")
	newStr := str(params, "newString")
	if oldStr == "" || oldStr == newStr {
		return fail("MachineServer.FileError", "oldString must be non-empty and differ from newString")
	}
	b, err := root.ReadFile(file)
	if err != nil {
		return fileFailure(err)
	}
	text := string(b)
	count := strings.Count(text, oldStr)
	if count == 0 {
		return fail("MachineServer.FileError", "the text was not found in "+str(params, "path"))
	}
	replaceAll, _ := params["replaceAll"].(bool)
	if count > 1 && !replaceAll {
		return fail("MachineServer.FileError",
			fmt.Sprintf("found %d occurrences; provide more context or replaceAll", count))
	}
	n := 1
	if replaceAll {
		n = -1
	}
	updated := strings.Replace(text, oldStr, newStr, n)
	delta := int64(len(updated) - len(text))
	if delta > 0 {
		if err := r.checkQuota(delta); err != nil {
			return fail("MachineServer.QuotaExceeded", err.Error())
		}
	}
	if err := root.WriteFile(file, []byte(updated), 0o644); err != nil {
		return fileFailure(err)
	}
	return ok(map[string]any{"kind": "edit", "path": filepath.Join(root.Name(), file), "occurrences": count, "isError": false})
}

func (r *Runtime) fileReadHandler(params map[string]any, base string) map[string]any {
	file, err := workspaceName(base, str(params, "path"))
	if err != nil {
		return fail("MachineServer.Refused", err.Error())
	}
	root, err := openWorkspace(base, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ok(map[string]any{"kind": "missing", "isError": false})
		}
		return fileFailure(err)
	}
	defer root.Close()
	b, err := root.ReadFile(file)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ok(map[string]any{"kind": "missing", "isError": false})
		}
		return fileFailure(err)
	}
	text := string(b)
	sum := sha256.Sum256(b)
	return ok(map[string]any{
		"kind": "read", "path": filepath.Join(root.Name(), file),
		"content": map[string]string{"text": text},
		"sha":     hex.EncodeToString(sum[:]),
		"isError": false,
	})
}

func (r *Runtime) fileWriteHandler(params map[string]any, base string) map[string]any {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	file, err := workspaceName(base, str(params, "path"))
	if err != nil {
		return fail("MachineServer.Refused", err.Error())
	}
	root, err := openWorkspace(base, true)
	if err != nil {
		return fileFailure(err)
	}
	defer root.Close()
	content := str(params, "content")
	var currentSha string
	var existingSize int64
	if b, readErr := root.ReadFile(file); readErr == nil {
		sum := sha256.Sum256(b)
		currentSha = hex.EncodeToString(sum[:])
		existingSize = int64(len(b))
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return fileFailure(readErr)
	}
	if baseSha := str(params, "baseSha"); baseSha != "" && baseSha != currentSha {
		return ok(map[string]any{"kind": "conflict", "currentSha": currentSha, "isError": false})
	}
	delta := int64(len(content)) - existingSize
	if delta > 0 {
		if err := r.checkQuota(delta); err != nil {
			return fail("MachineServer.QuotaExceeded", err.Error())
		}
	}
	if err := root.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return fileFailure(err)
	}
	if err := root.WriteFile(file, []byte(content), 0o644); err != nil {
		return fileFailure(err)
	}
	sum := sha256.Sum256([]byte(content))
	return ok(map[string]any{
		"kind": "written", "sha": hex.EncodeToString(sum[:]),
		"bytes": len(content), "isError": false,
	})
}
