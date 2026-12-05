package main

import (
	"reflect"
	"testing"
)

func TestSplitArgs(t *testing.T) {
	pos, flags := splitArgs([]string{"gma@main", "-y", "--json", "x"})
	if !reflect.DeepEqual(pos, []string{"gma@main", "x"}) || !flags["y"] || !flags["json"] || flags["fetch"] {
		t.Fatalf("pos=%v flags=%v", pos, flags)
	}
}

func TestShellJoinQuotes(t *testing.T) {
	got := shellJoin([]string{"git", "config", "credential.https://github.com.helper", "!gam credential", ""})
	want := `git config credential.https://github.com.helper '!gam credential' ''`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
