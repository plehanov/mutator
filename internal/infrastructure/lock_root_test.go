//go:build linux

package infrastructure

import "testing"

func TestLockRootIsSharedAcrossHomeOverrides(t *testing.T) {
	first, err := lockRoot()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	second, err := lockRoot()
	if err != nil || second != first {
		t.Fatalf("lock root changed with HOME: %q, %q (%v)", first, second, err)
	}
}
