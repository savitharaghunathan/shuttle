package inputlimit

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckAndReadFileBoundInputs(t *testing.T) {
	if err := Check([]byte("1234"), 4); err != nil {
		t.Fatalf("Check exact limit: %v", err)
	}
	if err := Check([]byte("12345"), 4); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Check over limit error=%v", err)
	}
	path := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(path, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(path, 4); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("ReadFile over limit error=%v", err)
	}
}
