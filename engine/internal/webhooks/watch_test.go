package webhooks

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/mrahmadt/footbridge/engine/internal/identity"
)

func testFileMonitor(t *testing.T, home string, active map[identity.Integration]bool) *fileMonitor {
	t.Helper()
	m, err := newFileMonitor(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	if failures := m.refresh(active); len(failures) != 0 {
		t.Fatalf("register source directories: %v", failures)
	}
	return m
}

func awaitFileEvent(t *testing.T, m *fileMonitor, integration identity.Integration, path string, operation fsnotify.Op) {
	t.Helper()
	timeout := time.NewTimer(3 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case event, ok := <-m.watcher.Events:
			if !ok {
				t.Fatal("watcher closed before the expected event")
			}
			source, relevant := m.sourceEvent(event)
			if relevant && source == integration && event.Name == path && event.Has(operation) {
				return
			}
		case err := <-m.watcher.Errors:
			t.Fatalf("watcher error: %v", err)
		case <-timeout.C:
			t.Fatal("a source filesystem change was not observed")
		}
	}
}

func TestMonitorObservesDatabaseAndWALWritesAndReplacement(t *testing.T) {
	_, paths := fileSourceHarness(t, time.Hour)
	home := os.Getenv("HOME")
	active := allSources()
	m := testFileMonitor(t, home, active)
	for _, integration := range sourceIntegrations {
		for _, suffix := range []string{"", "-wal"} {
			path := paths[integration] + suffix
			appendSourceFile(t, path)
			awaitFileEvent(t, m, integration, path, fsnotify.Write)

			replacement := path + ".replacement"
			if err := os.WriteFile(replacement, []byte("replacement\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(replacement, path); err != nil {
				t.Fatal(err)
			}
			awaitFileEvent(t, m, integration, path, fsnotify.Create)
			if failures := m.refresh(active); len(failures) != 0 {
				t.Fatalf("refresh after replacement: %v", failures)
			}
			appendSourceFile(t, path)
			awaitFileEvent(t, m, integration, path, fsnotify.Write)
		}
	}
}

func TestMonitorRepairsDirectoryReplacementAndDiscoversMailVersion(t *testing.T) {
	_, paths := fileSourceHarness(t, time.Hour)
	home := os.Getenv("HOME")
	active := map[identity.Integration]bool{identity.Mail: true, identity.Messages: true}
	m := testFileMonitor(t, home, active)
	dir := filepath.Dir(paths[identity.Messages])
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	awaitFileEvent(t, m, identity.Messages, dir, fsnotify.Rename)
	if failures := m.refresh(active); failures[identity.Messages] == nil {
		t.Fatal("a missing source directory did not report degraded monitoring")
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if failures := m.refresh(active); len(failures) != 0 {
		t.Fatalf("reattach recreated directory: %v", failures)
	}
	if err := os.WriteFile(paths[identity.Messages]+"-wal", []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	awaitFileEvent(t, m, identity.Messages, paths[identity.Messages]+"-wal", fsnotify.Create)

	version := filepath.Join(home, "Library", "Mail", "V11")
	data := filepath.Join(version, "MailData")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	awaitFileEvent(t, m, identity.Mail, version, fsnotify.Create)
	if failures := m.refresh(active); len(failures) != 0 {
		t.Fatalf("discover Mail version: %v", failures)
	}
	wal := filepath.Join(data, "Envelope Index-wal")
	if err := os.WriteFile(wal, []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	awaitFileEvent(t, m, identity.Mail, wal, fsnotify.Create)

	if failures := m.refresh(map[identity.Integration]bool{}); len(failures) != 0 {
		t.Fatalf("remove inactive watches: %v", failures)
	}
	if len(m.watcher.WatchList()) != 0 {
		t.Fatal("watch registrations survived after all sources became inactive")
	}
}

func TestMonitorIgnoresUnrelatedChanges(t *testing.T) {
	m := &fileMonitor{home: t.TempDir(), directories: map[string]watchedDirectory{}}
	for _, relative := range []string{
		"Library/Messages/chat.db-shm",
		"Library/Messages/Attachments/image.jpg",
		"Library/Messages/unrelated",
		"Library/Mail/V10/MailData/Envelope Index-shm",
		"Library/Mail/V10/account/INBOX/message.emlx",
		"Library/Mail/V10/MailData/unrelated",
		"Library/Mail/V10/MailData/Envelope Index.backup",
		"Library/Mail/Other/MailData/Envelope Index",
		"Library/Group Containers/group.net.whatsapp.WhatsApp.shared/ChatStorage.sqlite-shm",
		"Library/Group Containers/group.net.whatsapp.WhatsApp.shared/ContactsV2.sqlite",
		"Library/Group Containers/group.net.whatsapp.WhatsApp.shared/Message/Media/photo.jpg",
		"Library/Group Containers/group.other.app/ChatStorage.sqlite",
	} {
		for _, op := range []fsnotify.Op{fsnotify.Write, fsnotify.Create, fsnotify.Remove} {
			if _, relevant := m.sourceEvent(fsnotify.Event{Name: filepath.Join(m.home, relative), Op: op}); relevant {
				t.Errorf("unrelated change was considered a source event: %s (%v)", relative, op)
			}
		}
	}
	for _, relative := range []string{"Library/Messages/chat.db", "Library/Mail/V10/MailData/Envelope Index"} {
		if _, relevant := m.sourceEvent(fsnotify.Event{Name: filepath.Join(m.home, relative), Op: fsnotify.Chmod}); relevant {
			t.Errorf("attribute-only change triggered detection: %s", relative)
		}
	}
}

func TestMonitorObservesSQLiteWALCommit(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the synthetic SQLite WAL experiment")
	}
	home := t.TempDir()
	dir := filepath.Join(home, "Library", "Messages")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "chat.db")
	// Keep the writer connected so SQLite does not checkpoint/remove the WAL.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-c", `
import sqlite3, sys
c = sqlite3.connect(sys.argv[1])
c.execute("PRAGMA journal_mode=WAL")
c.execute("PRAGMA wal_autocheckpoint=0")
c.execute("CREATE TABLE message (id INTEGER PRIMARY KEY, text TEXT)")
c.commit()
print("ready", flush=True)
sys.stdin.readline()
c.execute("INSERT INTO message VALUES (1, 'synthetic')")
c.commit()
print("committed", flush=True)
sys.stdin.readline()
c.close()
`, path)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	scanner := bufio.NewScanner(out)
	if !scanner.Scan() || scanner.Text() != "ready" {
		t.Fatal("SQLite writer did not start")
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	m := testFileMonitor(t, home, map[identity.Integration]bool{identity.Messages: true})
	if _, err := in.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	if !scanner.Scan() || scanner.Text() != "committed" {
		t.Fatal("SQLite writer did not commit")
	}
	awaitFileEvent(t, m, identity.Messages, path+"-wal", fsnotify.Write)
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("the fixture changed the main database instead of committing only to the WAL")
	}
}
