package workspace

import (
	"os"
	"testing"
)

func TestCreateAndRemove(t *testing.T) {
	m := NewManager(t.TempDir())
	path, err := m.Create("20260802-120000-abcdef12")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("workspace still exists or unexpected error: %v", err)
	}
}

func TestCreateRejectsUnsafeTaskID(t *testing.T) {
	m := NewManager(t.TempDir())
	if _, err := m.Create("../bad"); err == nil {
		t.Fatal("expected error")
	}
}
