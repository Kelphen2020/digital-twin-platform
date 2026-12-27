package media

import (
	"encoding/json"
	"strconv"
	"strings"
)

// ffprobeOutput mirrors the subset of `ffprobe -print_format json` we consume.
type ffprobeOutput struct {
	Format struct {
		FormatName string `json:"format_name"`
		Duration   string `json:"duration"`
	} `json:"format"`
	Streams []struct {
		CodecType    string `json:"codec_type"`
		CodecName    string `json:"codec_name"`
		Width        int    `json:"width"`
		Height       int    `json:"height"`
		AvgFrameRate string `json:"avg_frame_rate"`
		RFrameRate   string `json:"r_frame_rate"`
	} `json:"streams"`
}

// fillProbeResult parses ffprobe JSON into a ProbeResult.
func fillProbeResult(result *ProbeResult, output []byte) {
	var parsed ffprobeOutput
	if err := json.Unmarshal(output, &parsed); err != nil {
		result.Error = "cannot parse ffprobe output"
		return
	}
	result.OK = true
	result.Format = parsed.Format.FormatName
	if parsed.Format.Duration != "" {
		if seconds, err := strconv.ParseFloat(parsed.Format.Duration, 64); err == nil {
			result.DurationSeconds = seconds
		}
	}
	for _, stream := range parsed.Streams {
		switch stream.CodecType {
		case "video":
			if result.VideoCodec == "" {
				result.VideoCodec = stream.CodecName
				result.Width = stream.Width
				result.Height = stream.Height
				result.FPS = formatFrameRate(stream.RFrameRate, stream.AvgFrameRate)
			}
		case "audio":
			if result.AudioCodec == "" {
				result.AudioCodec = stream.CodecName
			}
		}
	}
	if result.VideoCodec == "" && result.AudioCodec == "" {
		result.OK = false
		result.Error = "no audio or video streams found"
	}
}

// formatFrameRate turns "25/1" into "25" and "30000/1001" into "29.97".
func formatFrameRate(primary, fallback string) string {
	raw := primary
	if raw == "" {
		raw = fallback
	}
	if raw == "" {
		return ""
	}
	parts := strings.SplitN(raw, "/", 2)
	if len(parts) != 2 {
		return raw
	}
	num, err1 := strconv.ParseFloat(parts[0], 64)
	den, err2 := strconv.ParseFloat(parts[1], 64)
	if err1 != nil || err2 != nil || den == 0 {
		return raw
	}
	value := num / den
	if value == float64(int64(value)) {
		return strconv.Itoa(int(value))
	}
	return strconv.FormatFloat(value, 'f', 2, 64)
}
