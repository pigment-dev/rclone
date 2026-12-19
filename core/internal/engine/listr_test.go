package engine

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/walk"

	"github.com/pigment-dev/rclone/core/internal/model"
)

// listRFs is a local folder that can also list recursively, like Google
// Drive. It records which folders were listed, and how.
type listRFs struct {
	fs.Fs
	features *fs.Features
}

var listed struct {
	sync.Mutex
	list, listR []string
}

// full is dir's path with slashes, without the prefix Windows adds to long paths.
func (f *listRFs) full(dir string) string {
	return strings.TrimPrefix(filepath.ToSlash(filepath.Join(f.Root(), dir)), "//?/")
}

func (f *listRFs) Features() *fs.Features { return f.features }

func (f *listRFs) List(ctx context.Context, dir string) (fs.DirEntries, error) {
	listed.Lock()
	listed.list = append(listed.list, f.full(dir))
	listed.Unlock()
	return f.Fs.List(ctx, dir)
}

func (f *listRFs) listR(ctx context.Context, dir string, callback fs.ListRCallback) error {
	listed.Lock()
	listed.listR = append(listed.listR, f.full(dir))
	listed.Unlock()
	return walk.Walk(ctx, f.Fs, dir, true, -1, func(_ string, entries fs.DirEntries, err error) error {
		if err != nil {
			return err
		}
		return callback(entries)
	})
}

func init() {
	fs.Register(&fs.RegInfo{
		Name: "listrtest",
		NewFs: func(ctx context.Context, name, root string, m configmap.Mapper) (fs.Fs, error) {
			in, err := local.NewFs(ctx, name, root, m)
			if in == nil {
				return nil, err
			}
			ft := *in.Features()
			f := &listRFs{Fs: in, features: &ft}
			ft.ListR = f.listR
			return f, err
		},
	})
}

// The top-level part must not list the whole cloud tree again: on a large
// job that takes hours after every folder has already been synced.
func TestTopLevelPartDoesNotListSyncedFolders(t *testing.T) {
	base := shortDir(t)
	l, remote := filepath.Join(base, "l"), filepath.Join(base, "r")
	write(t, l, "top.txt", "t")
	write(t, l, "one/deep/a.txt", "a")
	write(t, l, "two [x]/b.txt", "b")
	write(t, remote, "one/deep/a.txt", "old a")
	write(t, remote, "two [x]/b.txt", "old b")
	write(t, remote, "gone/deep/old.txt", "old")
	write(t, remote, "old-top.txt", "old")
	j := job(l, remote, model.DirUpload, model.DeleteMirror, model.ConflictNewer)
	j.Safety.MaxDeletePercent = 99 // runs the deletion check as well
	sp := spec(t, j)
	sp.Remote = ":listrtest"
	listed.Lock()
	listed.list, listed.listR = nil, nil
	listed.Unlock()
	mustRun(t, sp)

	listed.Lock()
	defer listed.Unlock()
	root := filepath.ToSlash(remote)
	if slices.Contains(listed.listR, root) {
		t.Errorf("whole cloud tree listed by the top-level part: %v", listed.listR)
	}
	if !slices.Contains(listed.listR, root+"/one") {
		t.Errorf("folders should still use the fast listing: %v", listed.listR)
	}
	for _, d := range listed.list {
		if strings.HasPrefix(d, root+"/one/") {
			t.Errorf("synced folder listed again: %s", d)
		}
	}
	for _, rel := range []string{"gone/deep/old.txt", "old-top.txt"} {
		if _, ok := read(t, remote, rel); ok {
			t.Errorf("%s should be removed from the cloud", rel)
		}
	}
	for _, rel := range []string{"top.txt", "one/deep/a.txt", "two [x]/b.txt"} {
		want, _ := read(t, l, rel)
		if got, _ := read(t, remote, rel); got != want {
			t.Errorf("%s = %q, want %q", rel, got, want)
		}
	}
}
