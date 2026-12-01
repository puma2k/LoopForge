package httpapi

import (
	"regexp"
	"time"
)

// assistantClock is the user-facing time zone. The platform stores and returns
// UTC, but people read replies in Beijing time; a model quoting a raw UTC
// timestamp tells them a run started at 06:16 when it was 14:16.
var assistantClock = func() *time.Location {
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return loc
	}
	return time.FixedZone("Asia/Shanghai", 8*3600)
}()

var assistantNow = time.Now

var utcTimestampPattern = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z\b`)

// beijingTimestamps rewrites RFC 3339 UTC timestamps in a platform tool result
// to the same instant at +08:00. Fractional seconds are kept, so a value the
// model passes back (for example an expectedUpdatedAt guard) still compares
// equal on the server.
func beijingTimestamps(text string) string {
	return utcTimestampPattern.ReplaceAllStringFunc(text, func(raw string) string {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return raw
		}
		return t.In(assistantClock).Format(time.RFC3339Nano)
	})
}

// assistantPlatformResultForModel prepares a platform tool result for the
// model. Artifact bodies are documents the model may quote or edit verbatim,
// so their text is left untouched. Oversized list results keep their leading
// items with a notice instead of overflowing into a file the model cannot
// parse.
func assistantPlatformResultForModel(tool, text string) string {
	if tool == "runs_artifact_get" {
		return text
	}
	return fitAssistantToolResult(tool, beijingTimestamps(text))
}

var assistantWeekdays = [...]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

// assistantClockNote tells the model the current Beijing time and how to state
// times, so "today", "just now" and run timings match the user's clock.
func assistantClockNote() string {
	now := assistantNow().In(assistantClock)
	return "\nCurrent Beijing time: " + now.Format("2006-01-02 15:04") + " (" + assistantWeekdays[now.Weekday()] + "). Always express times in the reply as Beijing time (UTC+8), never UTC; timestamps in platform tool results are already converted to +08:00—read them as-is."
}
