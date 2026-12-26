package update

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRelease(t *testing.T) {
	for _, tc := range []struct {
		name, entry, version string
		corrupt, want        bool
	}{
		{"upgrade", "szu-net", "v1.9.0", false, true},
		{"same", "szu-net", "v1.10.0", false, false},
		{"downgrade", "szu-net", "v2.0.0", false, false},
		{"broken", "szu-net", "v1.9.0", true, false},
		{"wrong-path", "../szu-net", "v1.9.0", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			z := zip.NewWriter(&buf)
			w, err := z.Create(tc.entry)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprint(w, "binary")
			if err = z.Close(); err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(buf.Bytes())
			if tc.corrupt {
				digest[0]++
			}
			client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
				var body io.Reader
				switch r.URL.Path {
				case "/Yunmengqinghe/szu-net/releases/latest/download/szu-net-checksums.txt":
					body = strings.NewReader(fmt.Sprintf("version v1.10.0\n%x  szu-net-linux-amd64.zip\n", digest))
				case "/Yunmengqinghe/szu-net/releases/download/szu-net-v1.10.0/szu-net-linux-amd64.zip":
					body = bytes.NewReader(buf.Bytes())
				default:
					t.Fatal(r.URL)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(body)}, nil
			})}
			r, err := Check(t.Context(), client, "linux-amd64", tc.version)
			if err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(t.TempDir(), "new")
			if r.Newer {
				err = r.Download(t.Context(), client, dest)
			}
			b, readErr := os.ReadFile(dest)
			if tc.want {
				if err != nil || readErr != nil || string(b) != "binary" {
					t.Fatal(err, readErr, string(b))
				}
			} else if readErr == nil || r.Newer && err == nil {
				t.Fatal("unexpected update", err)
			}
		})
	}
}

func TestReplaceRollback(t *testing.T) {
	for _, fail := range []bool{true, false} {
		dir := t.TempDir()
		exe := filepath.Join(dir, "installed")
		stage := filepath.Join(dir, "new")
		for name, content := range map[string]string{exe: "old", stage: "new"} {
			if err := os.WriteFile(name, []byte(content), 0700); err != nil {
				t.Fatal(err)
			}
		}
		err := Replace(exe, stage, func() error {
			if b, e := os.ReadFile(exe); e != nil || string(b) != "new" {
				t.Fatal(e, string(b))
			}
			if fail {
				return errors.New("failed to start")
			}
			return nil
		})
		want := "new"
		if fail {
			want = "old"
		}
		b, e := os.ReadFile(exe)
		if e != nil || (err != nil) != fail || string(b) != want {
			t.Fatal(err, e, string(b))
		}
	}
}
