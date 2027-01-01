package src

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// setupRefresh prepares one playlist that every refresh reloads.
func setupRefresh(t *testing.T, epgSource string, channels int) (refresh func()) {
	t.Helper()
	dir := usePipelineFolders(t)
	useSettings(t, dir)

	source := System.Folder.Data + "source.m3u"
	writePlaylist(t, "source", channels)

	// Channels found in a guide are active.
	var guide strings.Builder
	guide.WriteString("<tv>")
	for i := 0; i < 2*channels; i++ {
		fmt.Fprintf(&guide, `<channel id="source.%d"><display-name>%d</display-name></channel>`, i, i)
	}
	guide.WriteString("</tv>")
	if err := os.WriteFile(System.Folder.Data+"X1.xml", []byte(guide.String()), 0644); err != nil {
		t.Fatal(err)
	}

	savedPMS, savedLimit := System.File.PMS, System.UnfilteredChannelLimit
	t.Cleanup(func() { System.File.PMS, System.UnfilteredChannelLimit = savedPMS, savedLimit })
	System.File.PMS = dir + "/pms.json"
	System.UnfilteredChannelLimit = 480
	if err := os.WriteFile(System.File.XEPG, []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}

	Settings.EpgSource = epgSource
	Settings.CacheImages = false
	Settings.Filter = map[int64]interface{}{}
	Settings.Files.HDHR = map[string]interface{}{}
	Settings.Files.XMLTV = map[string]interface{}{"X1": map[string]interface{}{"name": "Guide"}}
	Settings.Files.M3U = map[string]interface{}{"M1": map[string]interface{}{
		"name": "P", "file.source": source, "type": "m3u", "tuner": 2.0, "counter.download": 0.0, "counter.error": 0.0,
	}}

	return func() {
		refreshMutex.Lock()
		defer refreshMutex.Unlock()
		if err := getProviderData("m3u", ""); err != nil {
			t.Error(err)
		}
		if err := buildDatabaseDVR(); err != nil {
			t.Error(err)
		}
		buildXEPG(false)
	}
}

// The web page, the lineup and the playlist are requested while a refresh
// rebuilds the same data. That was a fatal "concurrent map iteration and map
// write", which ends the process and every stream with it.
func TestRequestsDuringARefresh(t *testing.T) {
	for _, epgSource := range []string{"PMS", "XEPG"} {
		t.Run(epgSource, func(t *testing.T) {
			refresh := setupRefresh(t, epgSource, 200)
			refresh()

			var stop atomic.Bool
			var wg sync.WaitGroup
			for name, request := range map[string]func() error{
				"web page": func() error {
					_, err := json.Marshal(setDefaultResponseData(ResponseStruct{}, true))
					return err
				},
				"lineup": func() error {
					_, err := getLineup()
					return err
				},
				"playlist": func() error {
					_, err := buildM3U([]string{"source"})
					return err
				},
			} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for !stop.Load() {
						if err := request(); err != nil {
							t.Errorf("%s: %v", name, err)
							return
						}
					}
				}()
			}

			for i := 0; i < 15; i++ {
				refresh()
			}
			stop.Store(true)
			wg.Wait()
		})
	}
}

// Until a rebuild is finished, requests get the previous channels, not the
// part that is done so far.
func TestRequestsSeeOnlyFinishedChannels(t *testing.T) {
	refresh := setupRefresh(t, "XEPG", 20)
	refresh()

	channels := func() string {
		t.Helper()
		page := setDefaultResponseData(ResponseStruct{}, true)
		lineup, err := getLineup()
		if err != nil {
			t.Fatal(err)
		}
		playlist, err := buildM3U([]string{"source"})
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("page %d, streams %s, groups %v, lineup %d, playlist %d",
			len(page.XEPG["epgMapping"].(map[string]interface{})), page.ClientInfo.Streams, page.Data.Playlist.M3U.Groups.Text,
			strings.Count(string(lineup), "GuideNumber"), strings.Count(playlist, "#EXTINF"))
	}
	const before = "page 20, streams 20 / 20, groups [source (20)], lineup 20, playlist 20"
	if got := channels(); got != before {
		t.Fatalf("after a refresh: %s, want %s", got, before)
	}

	// What a rebuild does first.
	Data.Streams.Active, Data.Streams.All = nil, nil
	Data.Playlist.M3U.Groups.Text = nil
	for id := range Data.XEPG.Channels {
		delete(Data.XEPG.Channels, id)
	}
	if got := channels(); got != before {
		t.Errorf("during a rebuild: %s, want %s", got, before)
	}

	writePlaylist(t, "source", 30)
	refresh()
	if got, want := channels(), "page 30, streams 30 / 30, groups [source (30)], lineup 30, playlist 30"; got != want {
		t.Errorf("after the next refresh: %s, want %s", got, want)
	}
}

// A page must not share its provider entries with the running system, which
// updates them while the page is being sent.
func TestWebPageGetsItsOwnProviderEntries(t *testing.T) {
	refresh := setupRefresh(t, "PMS", 5)
	refresh()

	page := setDefaultResponseData(ResponseStruct{}, true)
	entry := page.Settings.Files.M3U["M1"].(map[string]interface{})
	if entry["name"] != "P" {
		t.Fatalf("provider entry %v", entry)
	}
	withProviders(func() { Settings.Files.M3U["M1"].(map[string]interface{})["name"] = "changed" })
	if entry["name"] != "P" {
		t.Error("the page shares the provider entry")
	}
}

func TestNotificationsWhileThePageIsSent(t *testing.T) {
	saved := System.Notification
	t.Cleanup(func() { System.Notification = saved })

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			addNotification(Notification{Type: "info", Message: "test"})
		}
	}()
	for i := 0; i < 500; i++ {
		if _, err := json.Marshal(setDefaultResponseData(ResponseStruct{}, false).Notification); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
}

// The guide is built in the background at start-up, when requests are
// already answered: a refresh started then must not run at the same time.
func TestBackgroundBuildWaitsForARunningRefresh(t *testing.T) {
	refresh := setupRefresh(t, "XEPG", 20)
	refresh()
	writePlaylist(t, "source", 30)

	count := func() int { return len(getPublished().Channels) }

	refreshMutex.Lock() // a refresh is running
	getProviderData("m3u", "")
	buildDatabaseDVR()
	buildXEPG(true)
	time.Sleep(300 * time.Millisecond)
	during := count()
	refreshMutex.Unlock()
	if during != 20 {
		t.Errorf("%d channels: the background build ran during the refresh", during)
	}

	eventually(t, 5*time.Second, func() bool { return count() == 30 })
	refreshMutex.Lock() // until the build has ended
	refreshMutex.Unlock()
}
