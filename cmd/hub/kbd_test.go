package main

import "testing"

func TestParseKbdColor(t *testing.T) {
	conf := "current_mode: Static,\nbuiltins: {\n Static: (\n mode: Static,\n zone: r#None,\n colour1: (\n r: 255,\n g: 180,\n b: 7,\n ),\n colour2: (\n r: 1,\n g: 2,\n b: 3,\n ),"
	if got, err := parseKbdColor(conf); err != nil || got != "ffb407" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := parseKbdColor("nothing"); err == nil {
		t.Fatal("want an error when the colour is missing")
	}
}
