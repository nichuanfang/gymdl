package utils

import (
	"fmt"
	"strings"
)

// AudioQualityLine renders optional audio metadata as one HTML-safe body line.
func AudioQualityLine(extension, bitrate string, size int64) string {
	var details []string
	if extension = strings.TrimPrefix(strings.TrimSpace(extension), "."); extension != "" {
		details = append(details, EscapeHTML(strings.ToUpper(extension)))
	}
	if bitrate = strings.TrimSpace(bitrate); bitrate != "" && bitrate != "0" {
		details = append(details, EscapeHTML(bitrate)+" kbps")
	}
	if size > 0 {
		details = append(details, fmt.Sprintf("%.1f MB", float64(size)/(1024*1024)))
	}
	if len(details) == 0 {
		return ""
	}
	return "音质：" + strings.Join(details, " · ")
}
