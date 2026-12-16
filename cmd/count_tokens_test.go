package cmd

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/linanwx/nagobot/provider"
)

func TestCountTokensPrintsEachFile(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.md")
	b := filepath.Join(dir, "b.md")
	os.WriteFile(a, []byte("hello world"), 0o644)
	os.WriteFile(b, []byte("你好，世界。这是一个测试。"), 0o644)

	var buf bytes.Buffer
	countTokensCmd.SetOut(&buf)
	if err := runCountTokens(countTokensCmd, []string{a, b}); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%d %s\n%d %s\n",
		provider.EstimateTextTokens("hello world"), a,
		provider.EstimateTextTokens("你好，世界。这是一个测试。"), b)
	if buf.String() != want {
		t.Fatalf("got %q, want %q", buf.String(), want)
	}
}

func TestCountTokensFailsOnMissingFile(t *testing.T) {
	if err := runCountTokens(countTokensCmd, []string{filepath.Join(t.TempDir(), "missing.md")}); err == nil {
		t.Fatal("want error for a missing file")
	}
}
