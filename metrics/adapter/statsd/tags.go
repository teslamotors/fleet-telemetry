package statsd

import (
	"strings"

	sd "github.com/smira/go-statsd"
)

func sanitizeTag(s string) string {
	return strings.Map(func(r rune) rune {
		if r <= 0x20 || r == 0x7f {
			return '_'
		}
		switch r {
		case ':', '|', ',', '=':
			return '_'
		default:
			return r
		}
	}, s)
}

func getTags(labels map[string]string) []sd.Tag {
	tags := make([]sd.Tag, 0, len(labels))

	for key, value := range labels {
		tags = append(tags, sd.StringTag(sanitizeTag(key), sanitizeTag(value)))
	}

	return tags
}
