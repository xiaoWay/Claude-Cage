package workbench

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

func TestAboutUsesLocalBuildAndAuthenticatedUpdateEgress(t *testing.T) {
	// Proxy lookup prefers the lowercase name, so isolate both spellings from the host.
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("https_proxy", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	s := testServer(t)
	// A selected remote host must never own this software's build information.
	s.remote = newRemoteGateway(s.profile)
	s.remote.setRemote(true)
	t.Cleanup(s.remote.close)
	if got := request(s, "GET", "/api/client/about", "", "", false).Code; got != 401 {
		t.Fatalf("unauthenticated: %d", got)
	}
	if got := request(s, "POST", "/api/client/about", "https://untrusted.example", "{}", true).Code; got != 403 {
		t.Fatalf("origin: %d", got)
	}
	w := request(s, "GET", "/api/client/about", "", "", true)
	var build version.Build
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &build) != nil || build.Version != version.Version {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// The desktop gateway uses a separate configuration; ensure that the local
	// app's update profile is used instead of the gateway or selected workload.
	s.appUpdateConfigPath = filepath.Join(t.TempDir(), "not-configured.json")
	w = request(s, "POST", "/api/client/about", s.origin, "{}", true)
	var check appupdate.AboutCheck
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &check) != nil {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if check.Source.Status != "failed" || check.Release.Status != "failed" {
		t.Fatalf("%+v", check)
	}
	if strings.Contains(w.Body.String(), "secret") {
		t.Fatal("credentials leaked")
	}
}

func TestAboutUpdateChannelPersistsLocallyEvenOnRemoteHost(t *testing.T) {
	s := testServer(t)
	s.remote = newRemoteGateway(s.profile)
	s.remote.setRemote(true)
	t.Cleanup(s.remote.close)
	localProfile := t.TempDir()
	s.appUpdateConfigPath = filepath.Join(localProfile, "config.json")

	if got := request(s, "GET", "/api/client/update-channel", "", "", false).Code; got != 401 {
		t.Fatalf("unauthenticated: %d", got)
	}
	if got := request(s, "POST", "/api/client/update-channel", "https://untrusted.example", `{"channel":"beta"}`, true).Code; got != 403 {
		t.Fatalf("origin: %d", got)
	}
	w := request(s, "GET", "/api/client/update-channel", "", "", true)
	var pref appupdate.ChannelPreference
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &pref) != nil || pref.Channel != appupdate.ChannelStable {
		t.Fatalf("initial %d %s", w.Code, w.Body.String())
	}
	if got := request(s, "POST", "/api/client/update-channel", s.origin, `{"channel":"nightly"}`, true).Code; got != 400 {
		t.Fatalf("invalid channel: %d", got)
	}
	w = request(s, "POST", "/api/client/update-channel", s.origin, `{"channel":"beta"}`, true)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &pref) != nil || pref.Channel != appupdate.ChannelBeta {
		t.Fatalf("save beta %d %s", w.Code, w.Body.String())
	}
	if got := appupdate.LoadChannel(localProfile); got != appupdate.ChannelBeta {
		t.Fatalf("persisted local channel = %q, want beta", got)
	}
	w = request(s, "GET", "/api/client/update-channel", "", "", true)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &pref) != nil || pref.Channel != appupdate.ChannelBeta {
		t.Fatalf("reload %d %s", w.Code, w.Body.String())
	}
}

func TestAboutSourceUpdateRequiresAuthOriginAndBetaChannel(t *testing.T) {
	s := testServer(t)
	s.remote = newRemoteGateway(s.profile)
	s.remote.setRemote(true)
	t.Cleanup(s.remote.close)
	localProfile := t.TempDir()
	s.appUpdateConfigPath = filepath.Join(localProfile, "config.json")

	if got := request(s, "GET", "/api/client/source-update", "", "", false).Code; got != 401 {
		t.Fatalf("unauthenticated GET: %d", got)
	}
	if got := request(s, "POST", "/api/client/source-update", "https://untrusted.example", "{}", true).Code; got != 403 {
		t.Fatalf("origin POST: %d", got)
	}
	w := request(s, "GET", "/api/client/source-update", "", "", true)
	var st appupdate.SourceUpdateStatus
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &st) != nil || st.Phase != "idle" {
		t.Fatalf("initial status %d %s", w.Code, w.Body.String())
	}
	// Starting source build before enabling Beta channel must fail with 400.
	if got := request(s, "POST", "/api/client/source-update", s.origin, "{}", true).Code; got != 400 {
		t.Fatalf("expected 400 without Beta channel, got %d", got)
	}
	// Applying before a build is ready must fail with 409.
	if got := request(s, "POST", "/api/client/source-update/apply", s.origin, "{}", true).Code; got != 409 {
		t.Fatalf("expected 409 before ready, got %d", got)
	}
}

func TestAboutRollbackEndpointsRequireAuthOriginAndStayLocal(t *testing.T) {
	s := testServer(t)
	s.remote = newRemoteGateway(s.profile)
	s.remote.setRemote(true)
	t.Cleanup(s.remote.close)
	localProfile := t.TempDir()
	s.appUpdateConfigPath = filepath.Join(localProfile, "config.json")

	if got := request(s, "GET", "/api/client/rollback", "", "", false).Code; got != 401 {
		t.Fatalf("unauthenticated GET rollback: %d", got)
	}
	if got := request(s, "GET", "/api/client/rollback/targets", "", "", false).Code; got != 401 {
		t.Fatalf("unauthenticated GET rollback targets: %d", got)
	}
	if got := request(s, "POST", "/api/client/rollback", "https://untrusted.example", `{"kind":"release","version":"0.2.5"}`, true).Code; got != 403 {
		t.Fatalf("origin POST rollback: %d", got)
	}
	w := request(s, "GET", "/api/client/rollback", "", "", true)
	var st appupdate.RollbackStatus
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &st) != nil || st.Phase != "idle" {
		t.Fatalf("initial rollback status %d %s", w.Code, w.Body.String())
	}
	// Rollback targets and start must require Beta channel enabled.
	if got := request(s, "GET", "/api/client/rollback/targets", "", "", true).Code; got != 400 {
		t.Fatalf("expected 400 for rollback targets without Beta channel, got %d", got)
	}
	if got := request(s, "POST", "/api/client/rollback", s.origin, `{"kind":"release","version":"0.2.5"}`, true).Code; got != 400 {
		t.Fatalf("expected 400 for rollback start without Beta channel, got %d", got)
	}
	if err := appupdate.SaveChannel(localProfile, appupdate.ChannelBeta); err != nil {
		t.Fatal(err)
	}
	if got := request(s, "POST", "/api/client/rollback", s.origin, `{"kind":"invalid"}`, true).Code; got != 400 {
		t.Fatalf("expected 400 for invalid rollback kind, got %d", got)
	}
	if got := request(s, "POST", "/api/client/rollback/apply", s.origin, "{}", true).Code; got != 409 {
		t.Fatalf("expected 409 for apply before ready, got %d", got)
	}
}
