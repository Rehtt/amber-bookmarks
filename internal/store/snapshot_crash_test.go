package store

import (
	"bufio"
	"context"
	"database/sql/driver"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/rehtt/amber-bookmarks/internal/snapshot"
	"modernc.org/sqlite"
)

// Stop the child in the last write of the real transaction, or immediately
// after Commit returns. A TEMP trigger stays local to the child connection.
func TestSnapshotCommitCrash(t *testing.T) {
	if dir := os.Getenv("AMBER_TEST_CRASH_DIR"); dir != "" {
		before := os.Getenv("AMBER_TEST_CRASH_POINT") == "before"
		pause := func() { fmt.Println("at boundary"); time.Sleep(time.Minute) }
		if before {
			sqlite.MustRegisterScalarFunction("pause_snapshot", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
				pause()
				return nil, nil
			})
		}
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.db.SetMaxOpenConns(1)
		b := newBookmark(t, st, "https://example.org/")
		if _, err = st.EnqueueManual(t.Context(), JobKindSnapshot, b.ID, nil); err != nil {
			t.Fatal(err)
		}
		j, err := st.ClaimJob(t.Context(), JobKindSnapshot)
		if err != nil {
			t.Fatal(err)
		}
		files, err := snapshot.NewFiles(dir)
		if err != nil {
			t.Fatal(err)
		}
		staged, err := files.Stage(b.ID, "version", snapshot.Content{HTML: []byte("<p>article</p>")})
		if err != nil {
			t.Fatal(err)
		}
		if err = staged.Commit(); err != nil {
			t.Fatal(err)
		}
		if before {
			_, err = st.db.Exec(`CREATE TEMP TRIGGER pause_completion AFTER UPDATE OF status ON jobs
   WHEN NEW.status='done' BEGIN SELECT pause_snapshot(); END`)
			if err != nil {
				t.Fatal(err)
			}
		}
		if created, err := st.CompleteSnapshot(t.Context(), j.ID, newSnap(b.ID, "hash", staged.Dir())); err != nil || !created {
			t.Fatalf("complete: %v %v", created, err)
		}
		pause()
		return
	}
	for _, point := range []string{"before", "after"} {
		t.Run(point, func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSnapshotCommitCrash$")
			cmd.Env = append(os.Environ(), "AMBER_TEST_CRASH_DIR="+dir, "AMBER_TEST_CRASH_POINT="+point)
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			line, err := bufio.NewReader(out).ReadString('\n')
			cmd.Process.Kill()
			cmd.Wait()
			if err != nil || line != "at boundary\n" {
				t.Fatalf("boundary: %q %v", line, err)
			}
			st, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			dirs, err := st.SnapshotDirs(ctx)
			if err != nil {
				t.Fatal(err)
			}
			files, err := snapshot.NewFiles(dir)
			if err != nil {
				t.Fatal(err)
			}
			removed := files.CleanupOrphans(dirs, []int64{1})
			requeued, failed, err := st.RecoverRunningJobs(ctx)
			if err != nil || failed != 0 {
				t.Fatalf("recover: %d %v", failed, err)
			}
			j, err := st.GetJob(ctx, 1)
			if err != nil {
				t.Fatal(err)
			}
			b, err := st.GetBookmark(ctx, 1)
			if err != nil {
				t.Fatal(err)
			}
			data, fileErr := os.ReadFile(filepath.Join(dir, "snapshots", "1", "version", snapshot.FilePage))
			if point == "before" {
				if requeued != 1 || j.Status != JobQueued || j.Result != nil || len(dirs) != 0 || b.LastCheckedAt != nil || removed != 1 || !os.IsNotExist(fileErr) {
					t.Fatalf("pre-commit: %+v, %+v, %v, %v", j, b, dirs, fileErr)
				}
			} else if requeued != 0 || j.Status != JobDone || j.Result == nil || *j.Result != ResultCreated || len(dirs) != 1 || b.LastSnapshotAt == nil || removed != 0 || fileErr != nil || string(data) != "<p>article</p>" {
				t.Fatalf("post-commit: %+v, %+v, %v, %v", j, b, dirs, fileErr)
			}
		})
	}
}
