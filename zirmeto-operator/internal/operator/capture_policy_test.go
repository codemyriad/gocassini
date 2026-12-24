package operator

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCapturePolicySettingsPersistence(t *testing.T) {
	rt := newSettingsTestRuntime(t)
	for _, tc := range []struct {
		body   string
		want   bool
		status int
	}{
		{`{"quality":"balanced"}`, false, 200},
		{`{"quality":"balanced","retain_video":true}`, true, 200},
		{`{"quality":"fast"}`, true, 200},
		{`{"quality":"fast","retain_video":"yes"}`, true, 400},
		{`{"quality":"balanced","retain_video":false}`, false, 200},
	} {
		rec := httptest.NewRecorder()
		rt.handlePutSettings(rec, httptest.NewRequest(http.MethodPut, "/settings", strings.NewReader(tc.body)))
		if rec.Code != tc.status {
			t.Fatalf("%s: %d %s", tc.body, rec.Code, rec.Body.String())
		}
		if rt.currentSettings().RetainVideo != tc.want {
			t.Fatalf("%s: wrong runtime policy", tc.body)
		}
		loaded, err := LoadOrInitSettings(rt.settingsPath)
		if err != nil || loaded.RetainVideo != tc.want {
			t.Fatalf("%s: restart policy=%v err=%v", tc.body, loaded.RetainVideo, err)
		}
	}
}

func TestCapturePolicyFreshAndHardwareMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	fresh, err := LoadOrInitSettings(path)
	if err != nil || fresh.RetainVideo {
		t.Fatalf("fresh policy: %+v %v", fresh, err)
	}
	fresh.RetainVideo = true
	fresh.Source = sttSourceAuto
	fresh.HardwareFingerprint = "old-hardware"
	if err := Save(path, fresh); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadOrInitSettings(path)
	if err != nil || !loaded.RetainVideo {
		t.Fatalf("migration lost consent: %+v %v", loaded, err)
	}
}

func TestCapturePolicyPersistFailureDoesNotChangeRuntime(t *testing.T) {
	rt := newSettingsTestRuntime(t)
	// Parent is a file, so atomic save cannot create its settings directory.
	parent := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(parent, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	rt.settingsPath = filepath.Join(parent, "settings.json")
	rec := httptest.NewRecorder()
	rt.handlePutSettings(rec, httptest.NewRequest(http.MethodPut, "/settings", strings.NewReader(`{"quality":"balanced","retain_video":true}`)))
	if rec.Code != http.StatusInternalServerError || rt.currentSettings().RetainVideo {
		t.Fatalf("failed save applied: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRecordingAdmissionFreezesTrustedCapturePolicy(t *testing.T) {
	for _, video := range []bool{false, true} {
		t.Run(map[bool]string{false: "audio-only", true: "video-opt-in"}[video], func(t *testing.T) {
			rt, cleanup := newTestRuntime(t)
			defer cleanup()
			rt.settingsMu.Lock()
			rt.settings.RetainVideo = video
			rt.settings.TranscriptStyle = "verbatim"
			rt.settingsMu.Unlock()
			req := TriggerRequest{Platform: nextcloudTalkProvider, URL: "https://example.test/call/room", GuestName: defaultGuestName, TalkAuthMode: defaultTalkAuthMode, RetainVideo: !video, CaptureMode: "forged"}
			resp, start, err := rt.prepareRecordJob(context.Background(), nextcloudTalkProvider, `{"retain_video":true,"capture_mode":"forged"}`, req)
			if err != nil {
				t.Fatal(err)
			}
			job, err := rt.store.GetJob(context.Background(), resp.ID)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := decodeStoredTriggerRequest(job.RequestJSON)
			want := "audio-only"
			if video {
				want = "audio-video"
			}
			if err != nil || stored.RetainVideo != video || stored.CaptureMode != want {
				t.Fatalf("untrusted snapshot: %+v %v", stored, err)
			}
			// Change policy between admission and spawn. The accepted capture stays frozen.
			rt.settingsMu.Lock()
			rt.settings.RetainVideo = !video
			rt.settings.TranscriptStyle = "clean"
			rt.settingsMu.Unlock()
			var frozen string
			if err := rt.store.db.QueryRow("SELECT transcript_style FROM job_attempts WHERE job_id=?", job.ID).Scan(&frozen); err != nil || frozen != "verbatim" {
				t.Fatal(frozen, err)
			}
			observed := make(chan TriggerRequest, 1)
			rt.recordJobFn = func(_ context.Context, _ Job, child TriggerRequest) (recordResult, error) {
				observed <- child
				return recordResult{}, errors.New("test stop")
			}
			start()
			select {
			case child := <-observed:
				if child.RetainVideo != video || child.CaptureMode != want {
					t.Fatalf("active policy changed: %+v", child)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("child did not start")
			}
			rt.WaitForRecordJobs(5 * time.Second)
			// A new capture takes the changed trusted policy, including legacy requests.
			resp, _, err = rt.prepareRecordJob(context.Background(), nextcloudTalkProvider, "{}", req)
			if err != nil {
				t.Fatal(err)
			}
			job, err = rt.store.GetJob(context.Background(), resp.ID)
			if err != nil {
				t.Fatal(err)
			}
			var next TriggerRequest
			if err := json.Unmarshal([]byte(job.RequestJSON), &next); err != nil {
				t.Fatal(err)
			}
			if next.RetainVideo != !video {
				t.Fatal("new capture used stale consent")
			}
			rt.releaseRecordSlot()
		})
	}
}

func TestRecordChildGetsExplicitTrustedVideoFlag(t *testing.T) {
	for _, video := range []bool{false, true} {
		t.Run(map[bool]string{false: "audio-only", true: "opt-in"}[video], func(t *testing.T) {
			rt, cleanup, logPath, _ := newCLITestRuntime(t)
			defer cleanup()
			rt.settingsMu.Lock()
			rt.settings.RetainVideo = video
			rt.settingsMu.Unlock()
			rec := httptest.NewRecorder()
			rt.jobsHandler(rec, httptest.NewRequest(http.MethodPost, "/jobs?provider=nextcloud-talk", strings.NewReader(`{"platform":"nextcloud-talk","url":"https://example.test/call/room","retain_video":true}`)))
			if rec.Code != http.StatusAccepted {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
			var response createJobResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			waitForJobState(t, rt.store, response.ID, "succeeded")
			want := "--retain-video=false"
			if video {
				want = "--retain-video=true"
			}
			if !strings.Contains(readFileString(t, logPath), want) {
				t.Fatalf("child missing %s", want)
			}
		})
	}
}

func TestCapturePolicySettingsUseExistingAdminAuthorization(t *testing.T) {
	raw, err := os.ReadFile("../../../appinfo/info.xml")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		External struct {
			Routes []struct {
				URL    string `xml:"url"`
				Access string `xml:"access_level"`
				Verb   string `xml:"verb"`
			} `xml:"routes>route"`
		} `xml:"external-app"`
	}
	if err := xml.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, route := range manifest.External.Routes {
		if strings.Contains(route.URL, "settings(") {
			found = true
			if route.Access != "ADMIN" || !strings.Contains(route.Verb, "PUT") {
				t.Fatal(route)
			}
		}
	}
	if !found {
		t.Fatal("settings admin route missing")
	}
	rt, cleanup := newTestRuntime(t)
	defer cleanup()
	rt.cfg.APIToken = "capture-test-token"
	handler := newHTTPHandler(rt.logger, rt, ExAppConfig{})
	for _, token := range []string{"", "Bearer wrong"} {
		req := httptest.NewRequest(http.MethodPut, "/settings", strings.NewReader(`{"quality":"balanced","retain_video":true,"transcript_style":"verbatim"}`))
		req.Header.Set("Authorization", token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || rt.currentSettings().TranscriptStyle != "" || rt.currentSettings().RetainVideo {
			t.Fatalf("unauthorized settings write: %d", rec.Code)
		}
	}
}

func TestCaptureOnlyUpdatePreservesQualityPolicy(t *testing.T) {
	for _, source := range []string{sttSourceAuto, sttSourceUser} {
		for _, body := range []string{`{"retain_video":false}`, `{"retain_video":true}`, `{}`} {
			t.Run(source+body, func(t *testing.T) {
				rt := newSettingsTestRuntime(t)
				rt.settings.Source = source
				rt.settings.Quality = sttQualityBest
				rec := httptest.NewRecorder()
				rt.handlePutSettings(rec, httptest.NewRequest(http.MethodPut, "/settings", strings.NewReader(body)))
				if rec.Code != http.StatusOK {
					t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
				}
				// Read the file itself: loading derives an automatic tier from
				// this host, which says nothing about what the save wrote.
				raw, err := os.ReadFile(rt.settingsPath)
				if err != nil {
					t.Fatal(err)
				}
				var saved STTSettings
				if err := json.Unmarshal(raw, &saved); err != nil || saved.Source != source || saved.Quality != sttQualityBest {
					t.Fatalf("capture-only save changed quality policy: %+v, %v", saved, err)
				}
			})
		}
	}
}

func TestCaptureOnlySaveStillAllowsAutomaticHardwareMigration(t *testing.T) {
	rt := newSettingsTestRuntime(t)
	rec := httptest.NewRecorder()
	rt.handlePutSettings(rec, httptest.NewRequest(http.MethodPut, "/settings", strings.NewReader(`{"retain_video":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	stored, err := LoadOrInitSettings(rt.settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	want := detectSettings()
	stored.HardwareFingerprint = "previous-host"
	stored.Quality = sttQualityFast
	if want.Quality == stored.Quality {
		stored.Quality = sttQualityBest
	}
	if err := Save(rt.settingsPath, stored); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadOrInitSettings(rt.settingsPath)
	if err != nil || loaded.Source != sttSourceAuto || loaded.Quality != want.Quality || !loaded.RetainVideo {
		t.Fatalf("automatic policy did not adapt after consent save: %+v, %v", loaded, err)
	}
}

func TestExplicitQualityUpdateStillPinsPolicy(t *testing.T) {
	for _, quality := range []string{"balanced", "fast", "best", "", "ultra"} {
		t.Run(quality, func(t *testing.T) {
			rt := newSettingsTestRuntime(t)
			rec := httptest.NewRecorder()
			body, _ := json.Marshal(map[string]any{"quality": quality, "retain_video": true})
			rt.handlePutSettings(rec, httptest.NewRequest(http.MethodPut, "/settings", strings.NewReader(string(body))))
			if quality == "" || quality == "ultra" {
				if rec.Code != http.StatusBadRequest || rt.currentSettings().Source != sttSourceAuto || rt.currentSettings().RetainVideo {
					t.Fatalf("invalid quality changed settings: %d %+v", rec.Code, rt.currentSettings())
				}
				return
			}
			loaded, err := LoadOrInitSettings(rt.settingsPath)
			if rec.Code != http.StatusOK || err != nil || loaded.Source != sttSourceUser || loaded.Quality != quality || !loaded.RetainVideo {
				t.Fatalf("explicit quality was not pinned: %d %+v %v", rec.Code, loaded, err)
			}
		})
	}
}
