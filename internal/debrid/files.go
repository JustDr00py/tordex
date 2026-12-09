package debrid

import (
	"fmt"
	"path"
	"strings"
)

type remoteFile struct {
	ID       string
	Path     string
	Link     string
	Size     int64
	Selected bool
}

func selectFile(files []remoteFile, req ResolveRequest) (remoteFile, error) {
	if req.FileIdx < -1 {
		return remoteFile{}, fmt.Errorf("invalid file index %d", req.FileIdx)
	}
	if req.FilePath != "" {
		wanted := normalizePath(req.FilePath)
		var matches []remoteFile
		for _, f := range files {
			candidate := normalizePath(f.Path)
			if candidate != wanted && !strings.HasSuffix(candidate, "/"+wanted) && !strings.HasSuffix(wanted, "/"+candidate) {
				continue
			}
			if req.FileSize > 0 && f.Size > 0 && f.Size != req.FileSize { // 0 = provider didn't say
				continue
			}
			matches = append(matches, f)
		}
		if len(matches) == 1 {
			return matches[0], nil
		}
		if len(matches) == 0 {
			return remoteFile{}, fmt.Errorf("file path %q not found", req.FilePath)
		}
		return remoteFile{}, fmt.Errorf("file path %q is ambiguous", req.FilePath)
	}
	if req.FileIdx == -1 {
		if len(files) == 1 {
			return files[0], nil
		}
		return remoteFile{}, fmt.Errorf("file index required for %d files", len(files))
	}
	if len(files) != 1 {
		return remoteFile{}, fmt.Errorf("file path required to map metainfo index %d to %d provider files", req.FileIdx, len(files))
	}
	if req.FileIdx >= len(files) {
		return remoteFile{}, fmt.Errorf("file index %d outside %d files", req.FileIdx, len(files))
	}
	return files[req.FileIdx], nil
}

func normalizePath(p string) string {
	p = path.Clean(strings.ReplaceAll(p, "\\", "/"))
	return strings.TrimLeft(p, "/")
}
