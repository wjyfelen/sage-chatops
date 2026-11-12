package testutil

import "testing"

func TestHelpers(t *testing.T) {
	Must(t, true)
	Mustf(t, true, "x")
	if Sprint("a", 1, "b") != "a 1 b" {
		t.Fatal("sprint")
	}
	ft := &fakeTB{}
	Must(ft, false, "boom")
	Mustf(ft, false, "%s", "boom")
	if ft.n != 2 {
		t.Fatal("must not fail")
	}
}

type fakeTB struct {
	testing.TB
	n int
}

func (f *fakeTB) Helper()               { _ = f }
func (f *fakeTB) Fatal(...any)          { f.n++ }
func (f *fakeTB) Fatalf(string, ...any) { f.n++ }
