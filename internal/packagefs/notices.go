package packagefs

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const NoticeDir = ".skill-ledger-notices"

const MissingLicenseMessage = "No license file found; check the source's licensing terms manually."

type Notice struct {
	Path string // Relative to the source root, using forward slashes.
	Data []byte
	Mode fs.FileMode
}

func IsNoticeName(name string) bool {
	upper := strings.ToUpper(name)
	for _, prefix := range []string{"LICENSE", "LICENCE", "COPYING", "NOTICE", "COPYRIGHT"} {
		if upper == prefix || strings.HasPrefix(upper, prefix+".") || strings.HasPrefix(upper, prefix+"-") || strings.HasPrefix(upper, prefix+"_") {
			return true
		}
	}
	return false
}

func IsLicenseName(name string) bool {
	upper := strings.ToUpper(name)
	for _, prefix := range []string{"LICENSE", "LICENCE", "COPYING"} {
		if upper == prefix || strings.HasPrefix(upper, prefix+".") || strings.HasPrefix(upper, prefix+"-") || strings.HasPrefix(upper, prefix+"_") {
			return true
		}
	}
	return false
}

func IsAncestorNotice(noticePath, packagePath string) bool {
	if !IsNoticeName(path.Base(noticePath)) || packagePath == "." {
		return false
	}
	dir := path.Dir(noticePath)
	return dir == "." || strings.HasPrefix(packagePath, dir+"/")
}

func ReadLocalAncestorNotices(root, packageRoot string) ([]Notice, error) {
	rel, err := filepath.Rel(root, packageRoot)
	if err != nil || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("package is outside local source root")
	}
	rel = filepath.ToSlash(rel)
	if rel == "." {
		return nil, nil
	}
	var notices []Notice
	for dir := "."; ; {
		entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !IsNoticeName(entry.Name()) {
				continue
			}
			name := path.Join(dir, entry.Name())
			info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name)))
			if err != nil {
				return nil, err
			}
			if info.IsDir() {
				continue
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("ancestor notice %q must be a regular file", name)
			}
			data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
			if err != nil {
				return nil, err
			}
			notices = append(notices, Notice{Path: name, Data: data, Mode: info.Mode().Perm()})
		}
		if dir == path.Dir(rel) {
			break
		}
		if dir == "." {
			dir = strings.Split(rel, "/")[0]
		} else {
			remaining := strings.TrimPrefix(rel, dir+"/")
			dir = path.Join(dir, strings.Split(remaining, "/")[0])
		}
	}
	sort.Slice(notices, func(i, j int) bool { return notices[i].Path < notices[j].Path })
	return notices, nil
}

func AttachNotices(packageRoot string, notices []Notice) ([]string, error) {
	base := filepath.Join(packageRoot, NoticeDir)
	if _, err := os.Lstat(base); err == nil {
		return nil, fmt.Errorf("package already contains reserved %s directory", NoticeDir)
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if len(notices) == 0 {
		return nil, nil
	}
	paths := make([]string, 0, len(notices))
	for _, notice := range notices {
		clean := path.Clean(notice.Path)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") || clean != notice.Path {
			return nil, fmt.Errorf("invalid ancestor notice path %q", notice.Path)
		}
		destination := filepath.Join(base, filepath.FromSlash(clean))
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(destination, notice.Data, notice.Mode.Perm()); err != nil {
			return nil, err
		}
		paths = append(paths, path.Join(NoticeDir, clean))
	}
	sort.Strings(paths)
	return paths, nil
}

func AttachedNoticePaths(packageRoot string) ([]string, error) {
	base := filepath.Join(packageRoot, NoticeDir)
	if _, err := os.Lstat(base); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var paths []string
	err := filepath.WalkDir(base, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(packageRoot, name)
		if err != nil {
			return err
		}
		paths = append(paths, filepath.ToSlash(rel))
		return nil
	})
	return paths, err
}
