package secret

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestFileResolver_ReadTrimsAndReflectsRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "access-token")
	if err := os.WriteFile(path, []byte("  tok-v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := NewFileResolver(dir)

	got, err := r.Read("access-token")
	if err != nil || got != "tok-v1" {
		t.Fatalf("Read = %q, %v; want trimmed tok-v1", got, err)
	}

	// Rotation: a later write is picked up on the next Read (no restart/cache).
	if err := os.WriteFile(path, []byte("tok-v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.Read("access-token"); got != "tok-v2" {
		t.Fatalf("Read after rotation = %q; want tok-v2", got)
	}
}

func TestFileResolver_ReadOnceCachesImmutableValue(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cloud-id")
	if err := os.WriteFile(path, []byte("cloud-abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := NewFileResolver(dir)

	first, err := r.ReadOnce("cloud-id")
	if err != nil || first != "cloud-abc" {
		t.Fatalf("ReadOnce = %q, %v", first, err)
	}
	// A later change must NOT be observed: ReadOnce is for values that do not
	// rotate, so the first value is pinned.
	if err := os.WriteFile(path, []byte("cloud-xyz"), 0o600); err != nil {
		t.Fatal(err)
	}
	if again, _ := r.ReadOnce("cloud-id"); again != "cloud-abc" {
		t.Fatalf("ReadOnce after change = %q; want cached cloud-abc", again)
	}
}

// ReadOnce is called from concurrent tool invocations; run under -race.
func TestFileResolver_ReadOnceIsSafeForConcurrentUse(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cloud-id"), []byte("cid"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := NewFileResolver(dir)
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, err := r.ReadOnce("cloud-id"); err != nil || got != "cid" {
				t.Errorf("ReadOnce = %q, %v", got, err)
			}
			if got, err := r.Read("cloud-id"); err != nil || got != "cid" {
				t.Errorf("Read = %q, %v", got, err)
			}
		}()
	}
	wg.Wait()
}

// A failed first read must not be cached: the mount may simply not be ready yet.
func TestFileResolver_ReadOnceDoesNotCacheFailure(t *testing.T) {
	dir := t.TempDir()
	r := NewFileResolver(dir)
	if _, err := r.ReadOnce("cloud-id"); err == nil {
		t.Fatal("want an error before the file exists")
	}
	if err := os.WriteFile(filepath.Join(dir, "cloud-id"), []byte("late"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := r.ReadOnce("cloud-id"); err != nil || got != "late" {
		t.Fatalf("ReadOnce after the file appeared = %q, %v; want late", got, err)
	}
}

func TestFileResolver_NilResolverIsAnErrorNotAPanic(t *testing.T) {
	var r *FileResolver
	if _, err := r.Read("x"); err == nil {
		t.Fatal("Read on a nil resolver must error")
	}
	if _, err := r.ReadOnce("x"); err == nil {
		t.Fatal("ReadOnce on a nil resolver must error")
	}
}

func TestFileResolver_EmptyFileIsEmptyValueNotAnError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "empty"), []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := NewFileResolver(dir).Read("empty")
	if err != nil || got != "" {
		t.Fatalf("Read = %q, %v; want an empty value", got, err)
	}
}

func TestFileResolver_RejectsPathEscape(t *testing.T) {
	r := NewFileResolver(t.TempDir())
	for _, bad := range []string{"", "../etc/passwd", "sub/key"} {
		if _, err := r.Read(bad); err == nil {
			t.Fatalf("Read(%q) = nil error; want rejection", bad)
		}
	}
}

func TestFileResolver_MissingFileErrorHidesValue(t *testing.T) {
	r := NewFileResolver(t.TempDir())
	_, err := r.Read("absent")
	if err == nil {
		t.Fatal("missing file: want error")
	}
	// The key name may appear; a secret value cannot (there is none here), and
	// the message must reference the key, not dump file contents.
	if !strings.Contains(err.Error(), "absent") {
		t.Fatalf("error %q should reference the key name", err)
	}
}
