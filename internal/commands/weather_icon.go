package commands

import (
	"strconv"
	"strings"
)

// Match the public weather page. Open-Meteo supplies WMO codes, while
// provider-specific numbers use the Chinese description as a fallback.
func weatherIcon(icon, text string) string {
	if value, ok := strings.CutPrefix(icon, "wmo-"); ok && value != "" && value[0] >= '0' && value[0] <= '9' {
		if code, err := strconv.Atoi(value); err == nil {
			switch {
			case code == 0 || code == 1:
				return "sun"
			case code == 2:
				return "cloud-sun"
			case code == 3:
				return "cloudy"
			case code == 45 || code == 48:
				return "cloud-fog"
			case code >= 51 && code <= 57:
				return "cloud-drizzle"
			case code >= 61 && code <= 67 || code >= 80 && code <= 82:
				return "cloud-rain"
			case code >= 71 && code <= 77 || code == 85 || code == 86:
				return "cloud-snow"
			case code >= 95 && code <= 99:
				return "cloud-lightning"
			}
		}
	}
	switch icon {
	case "sun", "cloud-sun", "cloud", "cloudy", "cloud-fog", "cloud-drizzle", "cloud-rain", "cloud-hail", "cloud-snow", "cloud-lightning":
		return icon
	}
	for _, match := range []struct{ word, icon string }{
		{"雷", "cloud-lightning"}, {"冰雹", "cloud-hail"}, {"雪", "cloud-snow"},
		{"毛毛雨", "cloud-drizzle"}, {"阵雨", "cloud-drizzle"}, {"雨", "cloud-rain"},
		{"雾", "cloud-fog"}, {"霾", "cloud-fog"}, {"阴", "cloudy"},
		{"多云", "cloud-sun"}, {"晴", "sun"},
	} {
		if strings.Contains(text, match.word) {
			return match.icon
		}
	}
	return "cloud"
}
