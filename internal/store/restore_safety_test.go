package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestIncompleteSnapshotNeverPublishesDeletes(t *testing.T) {
	for _, change := range []string{"missing", "changed", "wrong UID", "invalid metadata"} {
		t.Run(change, func(t *testing.T) {
			s, _ := New(t.TempDir())
			putCard(t, s, "admin", "one", "first")
			putCard(t, s, "admin", "two", "second")
			snap, err := s.CreateSnapshot("admin", "test", false)
			if err != nil {
				t.Fatal(err)
			}
			putCard(t, s, "admin", "one", "latest")
			seq := s.CurrentSeq("admin")
			c, _ := s.Get("admin", "one")
			base := filepath.Join(s.snapshotsDir("admin"), snap.ID)
			file := filepath.Join(base, "contacts", "two.vcf")
			switch change {
			case "missing":
				err = os.Rename(file, file+".missing")
			case "changed":
				err = os.WriteFile(file, []byte("damaged"), 0644)
			case "wrong UID":
				err = os.Rename(file, filepath.Join(base, "contacts", "other.vcf"))
			case "invalid metadata":
				err = os.WriteFile(filepath.Join(base, "meta.json"), []byte("{}"), 0644)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := s.RestoreSnapshot("admin", snap.ID); err == nil {
				t.Fatal("incomplete snapshot accepted")
			}
			after, e := s.Get("admin", "one")
			if e != nil || after.ETag != c.ETag {
				t.Fatal("current contact changed")
			}
			if _, e := s.Get("admin", "two"); e != nil {
				t.Fatal(e)
			}
			if s.CurrentSeq("admin") != seq {
				t.Fatal("published an incorrect sync event")
			}
		})
	}
}

func TestRestoreLegacySnapshotAndSync(t *testing.T) {
	s, _ := New(t.TempDir())
	putCard(t, s, "admin", "one", "first")
	snap, e := s.CreateSnapshot("admin", "legacy", false)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := json.Marshal(snap)
	if e := os.WriteFile(filepath.Join(s.snapshotsDir("admin"), snap.ID, "meta.json"), data, 0644); e != nil {
		t.Fatal(e)
	}
	putCard(t, s, "admin", "two", "second")
	seq := s.CurrentSeq("admin")
	if err := s.RestoreSnapshot("admin", snap.ID); err != nil {
		t.Fatal(err)
	}
	added, deleted, current, err := s.ChangesSince("admin", seq)
	if err != nil || current != seq+2 || len(added) != 1 || added[0].UID != "one" || len(deleted) != 1 || deleted[0] != "two" {
		t.Fatalf("unexpected batch: %+v %v %d %v", added, deleted, current, err)
	}
}

func TestFailedJournalSwapRestoresOriginalDirectory(t *testing.T) {
	s, _ := New(t.TempDir())
	putCard(t, s, "admin", "one", "first")
	stage := filepath.Join(s.root, "admin", "stage")
	if e := os.Mkdir(stage, 0755); e != nil {
		t.Fatal(e)
	}
	s.mu.Lock()
	err := s.installRestoreLocked("admin", stage, filepath.Join(s.root, "missing-log"), "test")
	s.mu.Unlock()
	if err == nil {
		t.Fatal("missing journal accepted")
	}
	if _, e := s.Get("admin", "one"); e != nil || s.CurrentSeq("admin") != 1 {
		t.Fatal("rollback did not restore original data")
	}
}

func TestListWithSeqPairsEachBatchWithItsToken(t *testing.T) {
	s, _ := New(t.TempDir())
	putCard(t, s, "admin", "a", "first")
	first, seq, err := s.ListWithSeq("admin")
	if err != nil || len(first) != 1 || seq != 1 {
		t.Fatal(err, seq, len(first))
	}
	putCard(t, s, "admin", "b", "second")
	changes, _, seq, err := s.ChangesSince("admin", seq)
	if err != nil || len(changes) != 1 || changes[0].UID != "b" || seq != 2 {
		t.Fatal(err, seq, changes)
	}
	putCard(t, s, "admin", "c", "third")
	changes, _, _, err = s.ChangesSince("admin", seq)
	if err != nil || len(changes) != 1 || changes[0].UID != "c" {
		t.Fatal("skipped concurrent change", err)
	}
}
