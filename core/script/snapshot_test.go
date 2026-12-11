package script

import (
	"os"
	"path/filepath"
	"testing"
)

func writeResource(t *testing.T, dir, name, source string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotCompileGroupsEntries(t *testing.T) {
	dir := t.TempDir()
	writeResource(t, dir, "req.js", "$done({});")
	writeResource(t, dir, "resp.js", "$done({});")
	writeResource(t, dir, "cron.js", "$done({});")
	writeResource(t, dir, "event.js", "$done({});")
	writeResource(t, dir, "tool.js", "$done({});")

	snapshot := Compile([]string{
		`req = type=http-request,pattern=^https://a\.com,script-path=req.js,requires-body=true`,
		`resp = type=http-response,pattern=^https://a\.com,script-path=resp.js`,
		`job = type=cron,cronexp=` + "`0 * * * *`" + `,script-path=cron.js`,
		`net = type=event,event-name=network-changed,script-path=event.js`,
		`tool = type=generic,script-path=tool.js`,
		`# a comment`,
	}, dir, true)
	if len(snapshot.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v", snapshot.Diagnostics)
	}
	if len(snapshot.Request) != 1 || len(snapshot.Response) != 1 || len(snapshot.Cron) != 1 || len(snapshot.Generic) != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if len(snapshot.Events["network-changed"]) != 1 {
		t.Fatalf("events = %+v", snapshot.Events)
	}
	entry := snapshot.Request[0]
	if entry.Spec.Source != "$done({});" {
		t.Fatalf("source = %q", entry.Spec.Source)
	}
	if len(entry.Spec.Hash) != 64 {
		t.Fatalf("hash = %q", entry.Spec.Hash)
	}
	if !entry.Spec.RequiresBody {
		t.Fatal("requires-body lost")
	}
	if snapshot.Empty() {
		t.Fatal("empty snapshot")
	}
}

func TestSnapshotMatchUsesOriginalURL(t *testing.T) {
	dir := t.TempDir()
	writeResource(t, dir, "a.js", "$done({});")
	snapshot := Compile([]string{
		`a = type=http-request,pattern=^https://api\.example\.com/v1,script-path=a.js`,
	}, dir, true)
	if snapshot.MatchRequest("https://api.example.com/v1/users") == nil {
		t.Fatal("no match")
	}
	if snapshot.MatchRequest("https://api.example.com/v2/users") != nil {
		t.Fatal("unexpected match")
	}
	if snapshot.MatchResponse("https://api.example.com/v1/users") != nil {
		t.Fatal("request script must not match the response phase")
	}
}

func TestSnapshotDiagnostics(t *testing.T) {
	dir := t.TempDir()
	writeResource(t, dir, "ok.js", "$done({});")
	snapshot := Compile([]string{
		`bad-line`,
		`missing = type=generic,script-path=absent.js`,
		`escape = type=generic,script-path=../outside.js`,
		`badpattern = type=http-request,pattern=([,script-path=ok.js`,
	}, dir, true)
	if len(snapshot.Diagnostics) != 4 {
		t.Fatalf("diagnostics = %+v", snapshot.Diagnostics)
	}
	if !snapshot.Empty() {
		t.Fatalf("snapshot should hold no entries: %+v", snapshot)
	}
}

func TestSnapshotFind(t *testing.T) {
	dir := t.TempDir()
	writeResource(t, dir, "tool.js", "$done({});")
	snapshot := Compile([]string{`tool = type=generic,script-path=tool.js`}, dir, true)
	if snapshot.Find("tool") == nil {
		t.Fatal("Find missed the generic script")
	}
	if snapshot.Find("absent") != nil {
		t.Fatal("Find matched a missing name")
	}
}
