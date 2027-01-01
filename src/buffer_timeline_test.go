package src

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"proxfin/src/internal/streambuf"
)

func ffmpegArgs(t *testing.T, options string, offset time.Duration) []string {
	t.Helper()
	old := Settings.FFmpegOptions
	defer func() { Settings.FFmpegOptions = old }()
	Settings.FFmpegOptions = options
	_, args, err := bufferCommand("ffmpeg", streambuf.Source{PlaylistID: testPlaylistID, URL: "/media/a.ts", Offset: offset})
	if err != nil {
		t.Fatal(err)
	}
	return args
}

func TestReplacementFFmpegStartsAtTheOffset(t *testing.T) {
	setupBufferTest(t)

	args := ffmpegArgs(t, defaultFFmpegOptions, 90500*time.Millisecond)
	if got := strings.Join(args[len(args)-3:], " "); got != "-output_ts_offset 90.500 pipe:1" {
		t.Errorf("arguments end with %q", got)
	}

	for name, c := range map[string]struct {
		options string
		offset  time.Duration
	}{
		"first process":                 {defaultFFmpegOptions, 0},
		"source's own clock is kept":    {"-i [URL] -c copy -f mpegts -copyts pipe:1", time.Minute},
		"no pipe output in the options": {"-i [URL]", time.Minute},
	} {
		if args := ffmpegArgs(t, c.options, c.offset); indexOf(args, "-output_ts_offset") >= 0 {
			t.Errorf("%s: unexpected offset: %v", name, args)
		}
	}

	own := ffmpegArgs(t, "-i [URL] -c copy -f mpegts -output_ts_offset 5 pipe:1", time.Minute)
	if n := strings.Count(strings.Join(own, " "), "-output_ts_offset"); n != 1 {
		t.Errorf("user's own offset: %v", own)
	}
}

// testChannel writes a short H.264/AAC recording; its clock starts at zero.
func testChannel(t *testing.T, path string, seconds int) {
	t.Helper()
	out, err := exec.Command("ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", strconv.Itoa(seconds),
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-bf", "2", "-c:a", "aac", "-f", "mpegts", path).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v: %s", err, out)
	}
}

// checkTimeline fails if the video's timestamps ever stand still, go back
// or jump, and returns the number of frames.
func checkTimeline(t *testing.T, data []byte) int {
	t.Helper()
	file := filepath.Join(t.TempDir(), "capture.ts")
	if err := os.WriteFile(file, data, 0644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("ffprobe", "-v", "quiet", "-select_streams", "v:0",
		"-show_entries", "packet=dts_time", "-of", "csv=p=0", file).Output()
	if err != nil {
		t.Fatalf("ffprobe: %v", err)
	}

	frames, stuck, jumps := 0, 0, 0
	last := 0.0
	for _, line := range strings.Fields(string(out)) {
		dts, err := strconv.ParseFloat(strings.Trim(line, ","), 64)
		if err != nil {
			continue
		}
		if frames > 0 {
			switch d := dts - last; {
			case d < 0.01: // a frame lasts 0.04 s
				stuck++
			case d > 1:
				jumps++
			}
		}
		frames++
		last = dts
	}
	if stuck > 0 || jumps > 0 {
		t.Errorf("%d of %d frames do not advance the clock, %d jumps over 1 s", stuck, frames, jumps)
	}
	return frames
}

// A provider that restarts its feed restarts its clock. The viewers' clock
// carries on: with the source's timestamps every frame would be stuck at the
// old position until the new clock catches up, a frozen picture.
func TestProviderClockResetDoesNotFreezeThePicture(t *testing.T) {
	useRealFFmpeg(t)

	dir := t.TempDir()
	testChannel(t, filepath.Join(dir, "a.ts"), 15)
	part, err := os.ReadFile(filepath.Join(dir, "a.ts"))
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "reset.ts")
	if err := os.WriteFile(source, append(append([]byte(nil), part...), part...), 0644); err != nil {
		t.Fatal(err)
	}

	args := ffmpegArgs(t, strings.Replace(defaultFFmpegOptions, "[URL]", source, 1), 0)
	out, err := exec.Command(Settings.FFmpegPath, args...).Output()
	if err != nil {
		t.Fatal(err)
	}
	if n := checkTimeline(t, out); n != 750 {
		t.Errorf("%d frames, want 750", n)
	}
}

// When the buffer has to start ffmpeg again, a connected viewer's clock
// carries on as well.
func TestFFmpegRestartDoesNotFreezeThePicture(t *testing.T) {
	useRealFFmpeg(t)
	Settings.FFmpegOptions = defaultFFmpegOptions // restored by useRealFFmpeg

	source := filepath.Join(t.TempDir(), "a.ts")
	testChannel(t, source, 15)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bufferingStream(testPlaylistID, source, nil, nil, nil, "restart", w, r)
	}))
	defer srv.Close()
	res := watchStream(t, srv, "/", 20*time.Second, true)
	if !res.ended {
		t.Fatal("the stream did not end")
	}
	if n := checkTimeline(t, res.data); n != 2*375 { // two attempts
		t.Errorf("%d frames, want 750", n)
	}
}
