package aistudio

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStorageRefreshWithConcurrentWindowsReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), StorageStateName)
	if err := WriteStorageState(path, StorageState{Cookies: testValidSigningCookies("old")}); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	time.AfterFunc(20*time.Millisecond, func() { closed <- reader.Close() })
	err = WriteStorageState(path, StorageState{Cookies: testValidSigningCookies("new")})
	if closeErr := <-closed; err != nil || closeErr != nil {
		t.Fatalf("rename=%v close=%v", err, closeErr)
	}
	got, err := LoadStorageState(path)
	if err != nil || len(got.Cookies) == 0 || got.Cookies[0].Value != "new-sapisid" {
		t.Fatalf("credential not updated: %v", err)
	}
}
