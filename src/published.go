package src

import (
	"maps"
	"slices"
	"sync"

	"proxfin/src/internal/imgcache"
)

// publishedData is the result of the last finished rebuild of the channels.
//
// A refresh rebuilds Data step by step, in place. Requests (the web page,
// the lineup, the playlist) must not read Data: a map read during a write is
// fatal and ends the process with every stream. They read this copy, which
// is never changed, only replaced.
//
// The channels, streams and guide channels in it are shared with Data. That
// is safe because a rebuild replaces them and never changes them in place.
type publishedData struct {
	StreamsActive []interface{}
	StreamsAll    []interface{}

	GroupsText  []string
	GroupsValue []string

	PreviewActive   []string
	PreviewInactive []string

	Channels     map[string]interface{} // Data.XEPG.Channels
	XEPGCount    int64
	XMLTVMapping map[string]interface{}
	Images       *imgcache.Cache
}

var (
	publishedMutex sync.Mutex
	published      publishedData
)

func getPublished() publishedData {
	publishedMutex.Lock()
	defer publishedMutex.Unlock()
	return published
}

// publishStreams makes the streams visible to requests. It is called when
// buildDatabaseDVR has finished.
func publishStreams() {
	publishedMutex.Lock()
	defer publishedMutex.Unlock()

	published.StreamsActive = slices.Clone(Data.Streams.Active)
	published.StreamsAll = slices.Clone(Data.Streams.All)
	published.GroupsText = slices.Clone(Data.Playlist.M3U.Groups.Text)
	published.GroupsValue = slices.Clone(Data.Playlist.M3U.Groups.Value)
	published.PreviewActive = slices.Clone(Data.StreamPreviewUI.Active)
	published.PreviewInactive = slices.Clone(Data.StreamPreviewUI.Inactive)
}

// publishXEPG makes the channels and their guide visible to requests. It is
// called when they are complete.
func publishXEPG() {
	publishedMutex.Lock()
	defer publishedMutex.Unlock()

	published.Channels = maps.Clone(Data.XEPG.Channels)
	published.XEPGCount = Data.XEPG.XEPGCount
	published.XMLTVMapping = maps.Clone(Data.XMLTV.Mapping)
	published.Images = Data.Cache.Images
}

// currentSettings returns the settings for reading single values. Their
// provider entries must not be used without providerMutex.
func currentSettings() SettingsStruct {
	providerMutex.RLock()
	defer providerMutex.RUnlock()
	return Settings
}

// getSettings returns the settings with their own copy of the provider
// entries, which a refresh updates in place (see providerMutex).
func getSettings() SettingsStruct {
	providerMutex.RLock()
	defer providerMutex.RUnlock()

	settings := Settings
	settings.Files.HDHR = cloneProviders(Settings.Files.HDHR)
	settings.Files.M3U = cloneProviders(Settings.Files.M3U)
	settings.Files.XMLTV = cloneProviders(Settings.Files.XMLTV)
	return settings
}

func cloneProviders(providers map[string]interface{}) map[string]interface{} {
	clone := maps.Clone(providers)
	for id, p := range clone {
		if entry, ok := p.(map[string]interface{}); ok {
			clone[id] = maps.Clone(entry)
		}
	}
	return clone
}
