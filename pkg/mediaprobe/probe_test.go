package mediaprobe

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInspectActualPNGAndTruncatedPayload(t *testing.T) {
	var b bytes.Buffer
	m := image.NewNRGBA(image.Rect(0, 0, 24, 16))
	m.Set(2, 3, color.NRGBA{R: 40, G: 100, B: 200, A: 255})
	require.NoError(t, png.Encode(&b, m))
	p := filepath.Join(t.TempDir(), "image.bin")
	require.NoError(t, os.WriteFile(p, b.Bytes(), 0600))
	metadata, err := Inspect(t.Context(), p, b.Bytes())
	require.NoError(t, err)
	require.Equal(t, "image/png", metadata.MIMEType)
	require.Equal(t, 24, metadata.Width)
	require.Equal(t, 16, metadata.Height)
	_, err = Inspect(t.Context(), p, b.Bytes()[:40])
	require.Error(t, err)
	_, err = Inspect(t.Context(), p, []byte("<svg onload=evil>"))
	require.Error(t, err)
	file, err := os.OpenFile(p, os.O_RDWR, 0600)
	require.NoError(t, err)
	defer file.Close()
	_, err = InspectFile(t.Context(), file, int64(b.Len()-1))
	require.Error(t, err)
	require.NoError(t, file.Truncate(MaxBytes+1))
	_, err = InspectFile(t.Context(), file, MaxBytes)
	require.Error(t, err)
	metadata, err = InspectFile(t.Context(), file, MaxBytes+1)
	require.NoError(t, err, "a private large file is decoded without a whole-file byte slice")
	require.Equal(t, "image/png", metadata.MIMEType)
	require.Equal(t, 24, metadata.Width)
}
func TestInspectActualMP4AndWAVWithoutClientMeasurements(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe unavailable")
	}
	for _, kind := range []string{"video", "audio"} {
		t.Run(kind, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "asset.bin")
			args := []string{"-v", "error", "-f", "lavfi", "-i", "color=c=blue:s=48x32:r=24:d=0.5", "-c:v", "mpeg4", "-f", "mp4", "-y", p}
			if kind == "audio" {
				args = []string{"-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=0.5", "-f", "wav", "-y", p}
			}
			require.NoError(t, exec.CommandContext(context.Background(), "ffmpeg", args...).Run())
			data, err := os.ReadFile(p)
			require.NoError(t, err)
			metadata, err := Inspect(t.Context(), p, data)
			require.NoError(t, err)
			require.Equal(t, kind, metadata.Kind)
			require.InDelta(t, 0.5, metadata.DurationSeconds, 0.05)
			if kind == "video" {
				require.Equal(t, 48, metadata.Width)
				require.Equal(t, 32, metadata.Height)
				require.InDelta(t, 24, metadata.FPS, 0.01)
				require.Equal(t, "mp4", metadata.Format)
			}
		})
	}
}

func TestInspectCompleteFragmentedMP4AndMixedTrackDurations(t *testing.T) {
	for _, binary := range []string{"ffmpeg", "ffprobe"} {
		_, err := exec.LookPath(binary)
		require.NoError(t, err, "actual complete-duration regression requires %s", binary)
	}
	for _, tc := range []struct {
		name, video, audio string
		expected           float64
	}{
		{"fragmented-two-seconds", "2", "", 2},
		{"fragmented-fifteen-seconds", "15", "", 15},
		{"fragmented-sixteen-seconds", "16", "", 16},
		{"mixed-audio-track-is-longer", "2", "16", 16},
		{"mixed-video-track-is-longer", "15", "2", 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"-v", "error", "-f", "lavfi", "-i", "color=c=blue:s=256x256:r=24:d=" + tc.video}
			if tc.audio != "" {
				args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:duration="+tc.audio, "-c:a", "aac")
			}
			args = append(args, "-c:v", "mpeg4", "-movflags", "frag_keyframe+empty_moov", "-f", "mp4", "pipe:1")
			content, err := exec.CommandContext(t.Context(), "ffmpeg", args...).Output()
			require.NoError(t, err)
			measured, err := InspectComplete(t.Context(), content)
			require.NoError(t, err)
			require.Equal(t, "video", measured.Kind)
			require.Equal(t, 256, measured.Width)
			require.Equal(t, 256, measured.Height)
			require.InDelta(t, tc.expected, measured.DurationSeconds, 0.1)
		})
	}
}

func TestInspectCompleteRejectsUnknownOrNonFiniteTiming(t *testing.T) {
	for _, tc := range []struct {
		name, formatDuration, streamDuration string
	}{
		{"nan-format", "NaN", "2"},
		{"nan-stream", "1", "NaN"},
		{"infinite-stream", "1", "+Inf"},
		{"negative-stream", "1", "-2"},
		{"missing-timing", "N/A", "N/A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
			response := `{"streams":[{"codec_type":"video","width":256,"height":256,"duration":"` + tc.streamDuration + `","avg_frame_rate":"24/1","nb_read_packets":"48"}],"format":{"format_name":"mp4","duration":"` + tc.formatDuration + `"}}`
			script := "#!/bin/sh\ncat >/dev/null\nprintf '%s' '" + response + "'\n"
			require.NoError(t, os.WriteFile(filepath.Join(root, "ffprobe"), []byte(script), 0700))
			_, err := InspectComplete(t.Context(), []byte("only supplied synthetic bytes"))
			require.ErrorIs(t, err, ErrUnsupported, "packet counts and FPS cannot replace a missing duration")
		})
	}
}
