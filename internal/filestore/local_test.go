package filestore

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalSaveOpenStatDelete(t *testing.T) {
	root := t.TempDir()
	s, err := NewLocal(root, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	key, err := s.Save(ctx, "t1", "media", "image/png", []byte("hello"), "image/png")
	if err != nil || key == "" {
		t.Fatalf("key=%q err=%v", key, err)
	}
	rc, err := s.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "hello" {
		t.Fatalf("body=%q", body)
	}
	size, err := s.Stat(ctx, key)
	if err != nil || size != 5 {
		t.Fatalf("size=%d err=%v", size, err)
	}
	if err := s.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("open after delete err=%v want os.ErrNotExist", err)
	}
}

func TestLocalRejectsPathTraversal(t *testing.T) {
	s, err := NewLocal(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, key := range []string{
		"../escape", "/abs/path", "t1/../../escape", "t1/media/..", `t1\media\x`, "", "t1/media",
	} {
		if _, err := s.Open(ctx, key); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("key=%q err=%v want ErrInvalidKey", key, err)
		}
	}
}

func TestLocalRejectsOversize(t *testing.T) {
	s, err := NewLocal(t.TempDir(), 4)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Save(context.Background(), "t1", "media", "image/png", []byte("12345"), "image/png")
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err=%v want ErrTooLarge", err)
	}
}

func TestLocalSaveIsContentAddressed(t *testing.T) {
	root := t.TempDir()
	s, _ := NewLocal(root, 1<<20)
	ctx := context.Background()
	k1, err := s.Save(ctx, "t1", "media", "image/png", []byte("same"), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	k2, err := s.Save(ctx, "t1", "media", "image/png", []byte("same"), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	if k1 != k2 {
		t.Fatalf("identical content must yield identical key: %q vs %q", k1, k2)
	}
	entries, err := filepath.Glob(filepath.Join(root, "t1", "media", "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("files=%d want 1", len(entries))
	}
}

func TestLocalListReturnsSavedKeys(t *testing.T) {
	s, _ := NewLocal(t.TempDir(), 1<<20)
	ctx := context.Background()
	key, err := s.Save(ctx, "t1", "attachment", "application/pdf", []byte("pdf"), "application/pdf")
	if err != nil {
		t.Fatal(err)
	}
	infos, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, info := range infos {
		if info.Key == key && info.Size == 3 {
			found = true
		}
	}
	if !found {
		t.Fatalf("key %q not listed: %+v", key, infos)
	}
}
