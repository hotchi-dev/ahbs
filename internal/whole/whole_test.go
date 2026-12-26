package whole

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAFailedWriteKeepsTheOldFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state")
	if err := Write(p, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(p + ".part")
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("ne") // the disk is full here
	if err := Finish(f, p, errors.New("no space")); err == nil {
		t.Error("a short write went through")
	}
	if b, _ := os.ReadFile(p); string(b) != "old" {
		t.Errorf("now %q", b)
	}
	if err := Write(p, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "new" {
		t.Errorf("now %q", b)
	}
}
