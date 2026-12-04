package pkg

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestMirrorURLs(t *testing.T) {
	const origin = "https://github.com/lizongying/notools/releases/download/v0.1.33/nogit-linux-amd64-v0.1.33"

	t.Run("mirrors first in priority order then origin", func(t *testing.T) {
		got := MirrorURLs(origin, []string{"https://m1/", "https://m2"})
		want := []string{
			"https://m1/" + origin,
			"https://m2/" + origin,
			origin,
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("MirrorURLs = %v, want %v", got, want)
		}
	})

	t.Run("bare host gets https scheme", func(t *testing.T) {
		got := MirrorURLs(origin, []string{"gh.llkk.cc"})
		want := []string{"https://gh.llkk.cc/" + origin, origin}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("MirrorURLs = %v, want %v", got, want)
		}
	})

	t.Run("malformed entries dropped", func(t *testing.T) {
		got := MirrorURLs(origin, []string{"shturl.", "", "  ", "ghfast.top"})
		want := []string{"https://ghfast.top/" + origin, origin}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("MirrorURLs = %v, want %v", got, want)
		}
	})

	t.Run("no mirrors returns origin only", func(t *testing.T) {
		got := MirrorURLs(origin, nil)
		if !reflect.DeepEqual(got, []string{origin}) {
			t.Errorf("MirrorURLs = %v, want [origin]", got)
		}
	})

	t.Run("duplicate mirror collapsed", func(t *testing.T) {
		got := MirrorURLs(origin, []string{"https://m1", "https://m1"})
		want := []string{"https://m1/" + origin, origin}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("MirrorURLs = %v, want %v", got, want)
		}
	})

	t.Run("non-github origin is not mirrored", func(t *testing.T) {
		const local = "http://127.0.0.1:18080/owner/repo/releases/download/v1/x.zip"
		got := MirrorURLs(local, []string{"https://gh-proxy.com"})
		if !reflect.DeepEqual(got, []string{local}) {
			t.Errorf("MirrorURLs = %v, want [local]", got)
		}
	})
}

func TestIsGitHubHost(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://github.com/o/r/releases/download/v1/x", true},
		{"https://api.github.com/repos/o/r/releases/latest", true},
		{"https://GH-PROXY.com/https://github.com/o/r", false},
		{"https://gh.llkk.cc/https://github.com/o/r", false},
		{"http://127.0.0.1:18080/x", false},
		{"not a url", false},
	}
	for _, c := range cases {
		if got := isGitHubHost(c.url); got != c.want {
			t.Errorf("isGitHubHost(%q) = %v, want %v", c.url, got, c.want)
		}
	}
}

// TestDownloadReleaseAssetUsesMirror proves the install/add download path
// actually prefers a configured mirror over the origin.
func TestDownloadReleaseAssetUsesMirror(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Write([]byte("mirror-payload"))
	}))
	defer srv.Close()

	const asset = "https://github.com/lizongying/notools/releases/download/v1/nogit-linux-amd64-v1"
	t.Setenv("NOLANG_MIRRORS", srv.URL)
	data, err := DownloadReleaseAsset(asset)
	if err != nil {
		t.Fatalf("DownloadReleaseAsset: %v", err)
	}
	if string(data) != "mirror-payload" {
		t.Errorf("data = %q, want mirror-payload", data)
	}
	// The mirror URL is <mirror>/https://github.com/... so the request path
	// must carry the full origin URL after the leading slash.
	if !strings.Contains(gotPath, "/https://github.com/lizongying/notools/") {
		t.Errorf("mirror request path = %q, want embedded origin URL", gotPath)
	}
}

// TestDownloadReleaseAssetFallsBackToOrigin: a mirror that returns 404 must
// not abort the download -- the origin is tried next.
func TestDownloadReleaseAssetFallsBackToOrigin(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("origin-payload"))
	}))
	defer good.Close()

	// Mirrors are base URLs prefixed onto a github.com asset, so neither the
	// failing nor the working "origin" here is really github. To exercise the
	// fallback we instead put two mirrors: first fails, second succeeds.
	t.Setenv("NOLANG_MIRRORS", bad.URL+","+good.URL)
	const asset = "https://github.com/o/r/releases/download/v1/x"
	data, err := DownloadReleaseAsset(asset)
	if err != nil {
		t.Fatalf("DownloadReleaseAsset: %v", err)
	}
	if string(data) != "origin-payload" {
		t.Errorf("data = %q, want origin-payload (second mirror)", data)
	}
}
