package desk

import (
	"os"
	"testing"
)

func TestR24Dump(t *testing.T) {
	d := os.Getenv("R24_OUT")
	for n, s := range map[string]string{"who": whoScript, "hook": hookScript} {
		if err := os.WriteFile(d+"/"+n+".sh", []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
