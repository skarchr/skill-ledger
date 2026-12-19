package git

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/packagefs"
)

var (
	scpPattern = regexp.MustCompile(`^(?:([^@/]+)@)?([^:/]+):(.+)$`)
	fullCommit = regexp.MustCompile(`^[0-9a-fA-F]{40}([0-9a-fA-F]{24})?$`)
	// Materialization reads Git blobs without LFS smudging; pointer files would
	// otherwise be imported in place of their content. Pointer format:
	// https://github.com/git-lfs/git-lfs/blob/main/docs/spec.md
	lfsHeader = []byte("version https://git-lfs.github.com/spec/v1\n")
)

type Runner interface {
	Run(ctx context.Context, args ...string) ([]byte, error)
}

type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = err.Error()
		}
		return nil, fmt.Errorf("git failed: %s", message)
	}
	return stdout.Bytes(), nil
}

type Manager struct {
	CacheDir   string
	Runner     Runner
	AllowLocal bool
}

type Request struct {
	URL     string
	Ref     string
	RefKind domain.RefKind
	Subpath string
}

type Package struct {
	Name   string
	Path   string
	Source domain.Source
}

type Result struct {
	Packages []Package
	Cleanup  func()
}

// NormalizeIdentity produces the mirror cache key, not a fetch URL. Credentials
// are omitted so different authentication methods share the same mirror.
func NormalizeIdentity(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("repository URL is required")
	}
	if match := scpPattern.FindStringSubmatch(raw); match != nil && !strings.Contains(raw, "://") {
		host := strings.ToLower(match[2])
		path := strings.TrimSuffix(match[3], "/")
		return "ssh://" + host + "/" + path, nil
	}
	parsed, err := url.Parse(raw)
	if err == nil && parsed.Scheme != "" {
		if parsed.Scheme == "file" {
			return canonicalLocal(parsed.Path)
		}
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		host := strings.ToLower(parsed.Hostname())
		port := parsed.Port()
		if (parsed.Scheme == "https" && port == "443") || (parsed.Scheme == "http" && port == "80") || (parsed.Scheme == "ssh" && port == "22") {
			port = ""
		}
		if port != "" {
			host += ":" + port
		}
		parsed.Host = host
		parsed.User = nil
		parsed.Path = strings.TrimSuffix(parsed.Path, "/")
		parsed.RawQuery = ""
		parsed.Fragment = ""
		return parsed.String(), nil
	}
	return canonicalLocal(raw)
}

func PortableRemoteURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if err := validateFetchURL(raw); err != nil {
		return "", err
	}
	identity, err := NormalizeIdentity(raw)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(identity, "file://") {
		return "", fmt.Errorf("local Git repository paths are not portable; use a remote URL or a configured local source")
	}
	if match := scpPattern.FindStringSubmatch(raw); match != nil && !strings.Contains(raw, "://") {
		user := ""
		if match[1] != "" {
			user = match[1] + "@"
		}
		return "ssh://" + user + strings.ToLower(match[2]) + "/" + strings.TrimSuffix(match[3], "/"), nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" {
		return "", fmt.Errorf("repository must use a remote URL")
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if (parsed.Scheme == "https" && port == "443") || (parsed.Scheme == "http" && port == "80") || (parsed.Scheme == "ssh" && port == "22") {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	parsed.Host = host
	if parsed.Scheme == "ssh" && parsed.User != nil && parsed.User.Username() != "" {
		parsed.User = url.User(parsed.User.Username())
	} else {
		parsed.User = nil
	}
	parsed.Path = strings.TrimSuffix(parsed.Path, "/")
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String(), nil
}

func canonicalLocal(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, evalErr := filepath.EvalSymlinks(abs); evalErr == nil {
		abs = resolved
	}
	return "file://" + filepath.ToSlash(filepath.Clean(abs)), nil
}

// Authentication belongs in credential helpers or SSH, never in a URL
// persisted in the mirror config. Do not echo rejected input in errors.
func validateFetchURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "::") && !strings.Contains(raw, "://") {
		return fmt.Errorf("Git remote helper URLs are not supported")
	}
	if scpPattern.MatchString(raw) && !strings.Contains(raw, "://") {
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid repository URL")
	}
	if parsed.Scheme == "" {
		return nil
	}
	scheme := strings.ToLower(parsed.Scheme)
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return fmt.Errorf("repository URLs cannot contain query parameters or fragments; use Git credential helpers or SSH")
	}
	if parsed.User != nil {
		_, password := parsed.User.Password()
		if scheme != "ssh" || password {
			return fmt.Errorf("repository URLs cannot contain credentials; use Git credential helpers or SSH")
		}
	}
	switch scheme {
	case "https", "http", "ssh", "git", "file":
	default:
		return fmt.Errorf("unsupported repository URL scheme")
	}
	return nil
}

func (m Manager) Resolve(ctx context.Context, request Request) (Result, error) {
	results, itemErrors, err := m.ResolveMany(ctx, []Request{request})
	if err != nil {
		return Result{}, err
	}
	if itemErrors[0] != nil {
		return Result{}, itemErrors[0]
	}
	return results[0], nil
}

// ResolveMany requires the same repository identity, ref, and ref kind for all
// requests. Returned slices match request order; per-subpath failures are in the
// error slice. The caller must clean up each successful result.
func (m Manager) ResolveMany(ctx context.Context, requests []Request) ([]Result, []error, error) {
	if len(requests) == 0 {
		return nil, nil, nil
	}
	request := requests[0]
	for _, item := range requests {
		if err := validateFetchURL(item.URL); err != nil {
			return nil, nil, err
		}
	}
	if m.Runner == nil {
		m.Runner = ExecRunner{}
	}
	identity, err := NormalizeIdentity(request.URL)
	if err != nil {
		return nil, nil, err
	}
	if strings.HasPrefix(identity, "file://") && !m.AllowLocal {
		return nil, nil, fmt.Errorf("local Git repository paths are not portable; use a remote URL or a configured local source")
	}
	storedURL := identity
	if !strings.HasPrefix(identity, "file://") {
		storedURL, err = PortableRemoteURL(request.URL)
		if err != nil {
			return nil, nil, err
		}
	}
	fetchURL := strings.TrimSpace(request.URL)
	mirror, unlock, err := m.prepareMirror(ctx, identity, fetchURL)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	revision, ref, refKind, err := m.resolveRevision(ctx, mirror, request.Ref, request.RefKind)
	if err != nil {
		return nil, nil, err
	}
	results := make([]Result, len(requests))
	itemErrors := make([]error, len(requests))
	for i, item := range requests {
		itemIdentity, identityErr := NormalizeIdentity(item.URL)
		if identityErr != nil || itemIdentity != identity || item.Ref != request.Ref || item.RefKind != request.RefKind {
			for _, result := range results {
				if result.Cleanup != nil {
					result.Cleanup()
				}
			}
			return nil, nil, fmt.Errorf("Git batch requests must use the same repository and ref")
		}
		result, resolveErr := m.resolveFromMirror(ctx, mirror, storedURL, ref, refKind, revision, item.Subpath)
		if resolveErr != nil {
			itemErrors[i] = resolveErr
			continue
		}
		results[i] = result
	}
	return results, itemErrors, nil
}

func (m Manager) resolveFromMirror(ctx context.Context, mirror, storedURL, ref string, refKind domain.RefKind, revision, requestedSubpath string) (Result, error) {
	subpath, err := cleanSubpath(requestedSubpath)
	if err != nil {
		return Result{}, err
	}
	tmp, err := os.MkdirTemp("", "skill-ledger-git-")
	if err != nil {
		return Result{}, err
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	root := filepath.Join(tmp, "tree")
	if err := os.MkdirAll(root, 0o755); err != nil {
		cleanup()
		return Result{}, err
	}
	if err := m.materialize(ctx, mirror, revision, subpath, root); err != nil {
		cleanup()
		return Result{}, err
	}
	packages, err := discoverMaterialized(root, storedURL, ref, refKind, revision, subpath)
	if err != nil {
		cleanup()
		return Result{}, err
	}
	tree, err := m.Runner.Run(ctx, "-C", mirror, "ls-tree", "-r", "-z", "--full-tree", revision)
	if err != nil {
		cleanup()
		return Result{}, err
	}
	blobCache := make(map[string][]byte)
	for _, pkg := range packages {
		notices, noticeErr := m.ancestorNotices(ctx, mirror, tree, pkg.Source.Subpath, blobCache)
		if noticeErr == nil {
			_, noticeErr = packagefs.AttachNotices(pkg.Path, notices)
		}
		if noticeErr != nil {
			cleanup()
			return Result{}, noticeErr
		}
	}
	return Result{Packages: packages, Cleanup: cleanup}, nil
}

func (m Manager) ancestorNotices(ctx context.Context, mirror string, tree []byte, packageSubpath string, blobCache map[string][]byte) ([]packagefs.Notice, error) {
	var notices []packagefs.Notice
	for _, record := range bytes.Split(tree, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		parts := bytes.SplitN(record, []byte{'\t'}, 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("unexpected git tree record")
		}
		fields := strings.Fields(string(parts[0]))
		if len(fields) != 3 {
			return nil, fmt.Errorf("unexpected git tree metadata")
		}
		name := string(parts[1])
		if !packagefs.IsAncestorNotice(name, packageSubpath) {
			continue
		}
		mode, objectType, objectID := fields[0], fields[1], fields[2]
		if objectType != "blob" || (mode != "100644" && mode != "100755") {
			return nil, fmt.Errorf("ancestor notice %q must be a regular file", name)
		}
		data, ok := blobCache[objectID]
		if !ok {
			var err error
			data, err = m.Runner.Run(ctx, "-C", mirror, "cat-file", "blob", objectID)
			if err != nil {
				return nil, err
			}
			blobCache[objectID] = data
		}
		if bytes.HasPrefix(data, lfsHeader) {
			return nil, fmt.Errorf("Git LFS pointer %q is not supported", name)
		}
		fileMode := os.FileMode(0o644)
		if mode == "100755" {
			fileMode = 0o755
		}
		notices = append(notices, packagefs.Notice{Path: name, Data: data, Mode: fileMode})
	}
	sort.Slice(notices, func(i, j int) bool { return notices[i].Path < notices[j].Path })
	return notices, nil
}

func (m Manager) prepareMirror(ctx context.Context, identity, fetchURL string) (string, func(), error) {
	sum := sha256.Sum256([]byte(identity))
	mirrorRoot := filepath.Join(m.CacheDir, "git")
	if err := os.MkdirAll(mirrorRoot, 0o700); err != nil {
		return "", nil, err
	}
	mirror := filepath.Join(mirrorRoot, hex.EncodeToString(sum[:])+".git")
	unlock, err := lockMirror(ctx, mirror+".lock")
	if err != nil {
		return "", nil, err
	}
	fail := func(err error) (string, func(), error) {
		unlock()
		return "", nil, err
	}
	if _, err := os.Stat(mirror); os.IsNotExist(err) {
		if _, runErr := m.Runner.Run(ctx, "clone", "--mirror", "--", fetchURL, mirror); runErr != nil {
			_ = os.RemoveAll(mirror)
			return fail(redactError(runErr, fetchURL))
		}
	} else if err != nil {
		return fail(err)
	} else {
		if _, err := m.Runner.Run(ctx, "-C", mirror, "remote", "set-url", "origin", fetchURL); err != nil {
			return fail(redactError(err, fetchURL))
		}
		if _, err := m.Runner.Run(ctx, "-C", mirror, "fetch", "--prune", "origin", "+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*"); err != nil {
			return fail(redactError(err, fetchURL))
		}
	}
	return mirror, unlock, nil
}

func (m Manager) resolveRevision(ctx context.Context, mirror, ref string, kind domain.RefKind) (revision, resolvedRef string, resolvedKind domain.RefKind, err error) {
	if ref == "" {
		out, runErr := m.Runner.Run(ctx, "-C", mirror, "symbolic-ref", "HEAD")
		if runErr != nil {
			return "", "", "", fmt.Errorf("remote HEAD is not an identifiable branch: %w", runErr)
		}
		full := strings.TrimSpace(string(out))
		const prefix = "refs/heads/"
		if !strings.HasPrefix(full, prefix) {
			return "", "", "", fmt.Errorf("remote HEAD does not name a branch")
		}
		ref, kind = strings.TrimPrefix(full, prefix), domain.RefBranch
	}
	var expression string
	switch kind {
	case domain.RefBranch:
		expression = "refs/heads/" + ref + "^{commit}"
	case domain.RefTag:
		expression = "refs/tags/" + ref + "^{commit}"
	case domain.RefCommit:
		if !fullCommit.MatchString(ref) {
			return "", "", "", fmt.Errorf("pinned commits must use a full object ID")
		}
		expression = ref + "^{commit}"
	default:
		return "", "", "", fmt.Errorf("ref kind must be branch, tag, or commit")
	}
	out, runErr := m.Runner.Run(ctx, "-C", mirror, "rev-parse", "--verify", expression)
	if runErr != nil {
		return "", "", "", runErr
	}
	return strings.TrimSpace(string(out)), ref, kind, nil
}

func (m Manager) materialize(ctx context.Context, mirror, revision, subpath, destination string) error {
	// NUL-delimited ls-tree output preserves tabs and newlines in filenames:
	// https://git-scm.com/docs/git-ls-tree#_output_format
	args := []string{"-C", mirror, "ls-tree", "-r", "-z", "--full-tree", revision}
	if subpath != "." {
		args = append(args, "--", subpath)
	}
	out, err := m.Runner.Run(ctx, args...)
	if err != nil {
		return err
	}
	records := bytes.Split(out, []byte{0})
	count := 0
	for _, record := range records {
		if len(record) == 0 {
			continue
		}
		metaPath := bytes.SplitN(record, []byte{'\t'}, 2)
		if len(metaPath) != 2 {
			return fmt.Errorf("unexpected git tree record")
		}
		meta := strings.Fields(string(metaPath[0]))
		if len(meta) != 3 {
			return fmt.Errorf("unexpected git tree metadata")
		}
		mode, objectType, objectID := meta[0], meta[1], meta[2]
		if objectType == "commit" || mode == "160000" {
			return fmt.Errorf("submodules are not supported in selected package")
		}
		if objectType != "blob" {
			continue
		}
		path := filepath.ToSlash(string(metaPath[1]))
		rel := path
		if subpath != "." {
			prefix := strings.TrimSuffix(subpath, "/") + "/"
			if !strings.HasPrefix(path, prefix) {
				continue
			}
			rel = strings.TrimPrefix(path, prefix)
		}
		if rel == "" || strings.HasPrefix(rel, "../") {
			return fmt.Errorf("git tree path escapes selected package")
		}
		data, err := m.Runner.Run(ctx, "-C", mirror, "cat-file", "blob", objectID)
		if err != nil {
			return err
		}
		if bytes.HasPrefix(data, lfsHeader) {
			return fmt.Errorf("Git LFS pointer %q is not supported", rel)
		}
		destinationPath := filepath.Join(destination, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(destinationPath), 0o755); err != nil {
			return err
		}
		switch mode {
		case "100644":
			err = os.WriteFile(destinationPath, data, 0o644)
		case "100755":
			err = os.WriteFile(destinationPath, data, 0o755)
		case "120000":
			err = os.Symlink(string(data), destinationPath)
		default:
			return fmt.Errorf("unsupported git mode %s at %q", mode, rel)
		}
		if err != nil {
			return err
		}
		count++
	}
	if count == 0 {
		return fmt.Errorf("selected repository subpath %q is empty or missing", subpath)
	}
	return nil
}

func discoverMaterialized(root, rawURL, ref string, refKind domain.RefKind, revision, subpath string) ([]Package, error) {
	var packagePaths []string
	if isRegular(filepath.Join(root, "SKILL.md")) {
		packagePaths = []string{root}
	} else {
		entries, err := os.ReadDir(root)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.IsDir() && isRegular(filepath.Join(root, entry.Name(), "SKILL.md")) {
				packagePaths = append(packagePaths, filepath.Join(root, entry.Name()))
			}
		}
	}
	if len(packagePaths) == 0 {
		return nil, fmt.Errorf("selected Git tree contains no skill packages")
	}
	packages := make([]Package, 0, len(packagePaths))
	for _, path := range packagePaths {
		name := filepath.Base(path)
		packageSubpath := subpath
		if path == root {
			if subpath == "." {
				name = repositoryName(rawURL)
			} else {
				name = filepath.Base(filepath.FromSlash(subpath))
			}
		} else if subpath == "." {
			packageSubpath = filepath.ToSlash(filepath.Base(path))
		} else {
			packageSubpath = strings.TrimSuffix(subpath, "/") + "/" + filepath.ToSlash(filepath.Base(path))
		}
		if err := packagefs.ValidateName(name); err != nil {
			return nil, err
		}
		if err := packagefs.ValidateImport(path); err != nil {
			return nil, err
		}
		packages = append(packages, Package{Name: name, Path: path, Source: domain.Source{
			Kind: domain.SourceGit, URL: rawURL, Ref: ref, RefKind: refKind, Revision: revision, Subpath: packageSubpath,
		}})
	}
	sort.Slice(packages, func(i, j int) bool { return packages[i].Name < packages[j].Name })
	return packages, nil
}

func cleanSubpath(path string) (string, error) {
	if path == "" {
		return ".", nil
	}
	path = filepath.ToSlash(filepath.Clean(path))
	if filepath.IsAbs(path) || path == ".." || strings.HasPrefix(path, "../") {
		return "", fmt.Errorf("repository subpath must be relative and cannot escape")
	}
	return path, nil
}

func isRegular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func repositoryName(raw string) string {
	trimmed := strings.TrimSuffix(strings.TrimSuffix(raw, "/"), ".git")
	if match := scpPattern.FindStringSubmatch(trimmed); match != nil && !strings.Contains(trimmed, "://") {
		trimmed = match[3]
	} else if parsed, err := url.Parse(trimmed); err == nil && parsed.Path != "" {
		trimmed = parsed.Path
	}
	return filepath.Base(filepath.FromSlash(strings.TrimSuffix(trimmed, "/")))
}

func redactError(err error, rawURL string) error {
	if err == nil {
		return nil
	}
	replacement := "<repository>"
	return fmt.Errorf("%s", strings.ReplaceAll(err.Error(), rawURL, replacement))
}
