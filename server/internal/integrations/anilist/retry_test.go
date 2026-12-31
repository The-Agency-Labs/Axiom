package anilist

import (
	"errors"
	"testing"
	"time"
)

func TestSyncTriesAFailedEntryAgain(t *testing.T) {
	e := newEnv(t)
	e.Mappings.AddTVDBShow(900, 1, 0, 95, 0)
	e.show("900", "S", sn(1, "2016-04-01", 1, 12))
	edited := e.Now().Add(-time.Hour)
	e.list.anime = []map[string]any{listEntry(95, 0, "TV", "CURRENT", 3, 12, with("updatedAt", edited.Unix()))}
	e.list.manga = []map[string]any{}
	e.TVDB.Err = errors.New("tvdb 503")
	if r, err := e.imp.Sync(ctx, e.user, "x", SyncOptions{SinceLast: true}); err != nil || len(r.Warnings) == 0 {
		t.Fatalf("the first sync should warn: %+v %v", r, err)
	}
	e.TVDB.Err = nil
	r, err := e.imp.Sync(ctx, e.user, "x", SyncOptions{SinceLast: true})
	if err != nil || len(r.Counts) == 0 {
		t.Fatalf("not tried again: %+v %v", r, err)
	}
	// Done now: nothing left to read.
	if r, err = e.imp.Sync(ctx, e.user, "x", SyncOptions{SinceLast: true}); err != nil || len(r.Counts) != 0 {
		t.Fatalf("read again after it worked: %+v %v", r, err)
	}
}
