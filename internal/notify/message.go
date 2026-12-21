package notify

import (
	"strconv"
	"strings"
	"time"
	"unicode"
)

// What a message says, in English (the webhook carries the rule ids for any
// translation): a title such as "[PocketCloud] Critical: <message>" and a
// short body of the alert's message, its server, since when, for a resolved
// one how long it lasted and who acknowledged it, and the panel's link.

const (
	// maxTitle is the most characters of a title: an e-mail's subject, a
	// push's title.
	maxTitle = 200
	// maxText is the most characters of an alert's message in a body.
	maxText = 1000
)

// look is how a message shows on the push services: ntfy's priority and
// tag, Gotify's priority.
type look struct {
	ntfyPriority   int
	tag            string
	gotifyPriority int
}

// lookOf picks a message's look: a problem by its severity, an escalation
// as critical, an end low. A test shows as an ordinary notification of
// each service, so that it is seen as the others are.
func lookOf(message Message) look {
	switch {
	case message.Event == EventTest || message.Alert == nil:
		return look{ntfyPriority: 3, tag: "information_source", gotifyPriority: 5}
	case message.Event == EventResolved:
		return look{ntfyPriority: 2, tag: "white_check_mark", gotifyPriority: 2}
	case message.Event == EventEscalated || message.Alert.Severity == "critical":
		return look{ntfyPriority: 5, tag: "rotating_light", gotifyPriority: 8}
	case message.Alert.Severity == "warning":
		return look{ntfyPriority: 4, tag: "warning", gotifyPriority: 5}
	default:
		return look{ntfyPriority: 3, tag: "information_source", gotifyPriority: 2}
	}
}

// title is a message's title, on one line and at most maxTitle characters.
func title(message Message) string {
	if message.Event == EventTest || message.Alert == nil {
		return "[PocketCloud] Test"
	}
	var lead string
	switch message.Event {
	case EventResolved:
		lead = "Resolved"
	case EventEscalated:
		lead = "Escalated to critical"
	default:
		lead = severityWord(message.Alert.Severity)
	}
	return truncate(collapse(oneLine("[PocketCloud] "+lead+": "+alertText(message.Alert))), maxTitle)
}

// severityWord is a severity as a title starts with it.
func severityWord(severity string) string {
	switch severity {
	case "critical":
		return "Critical"
	case "warning":
		return "Warning"
	case "info":
		return "Info"
	default:
		return "Alert"
	}
}

// alertText is an alert's message, or its rule when it has none.
func alertText(alert *Alert) string {
	if strings.TrimSpace(alert.Message) != "" {
		return alert.Message
	}
	return alert.Rule
}

// body is a message's text, its lines ending in "\n".
func body(channel Channel, message Message) string {
	var lines []string
	if message.Event == EventTest || message.Alert == nil {
		name := collapse(oneLine(channel.Name))
		if name == "" {
			name = "this channel"
		}
		lines = append(lines, "This is a test from PocketCloud: notifications through "+name+" work.")
	} else {
		alert := message.Alert
		lines = append(lines, truncate(collapse(oneLine(alertText(alert))), maxText), "")
		server := alert.HostName
		if server == "" {
			server = alert.Host
		}
		if server != "" {
			lines = append(lines, "Server: "+collapse(oneLine(server)))
		}
		if !alert.FirstSeen.IsZero() {
			lines = append(lines, "Since: "+since(alert.FirstSeen, channel.QuietTZ))
		}
		if message.Event == EventResolved {
			end := alert.ResolvedAt
			if end.IsZero() {
				end = message.SentAt
			}
			if !alert.FirstSeen.IsZero() && !end.IsZero() {
				lines = append(lines, "Lasted "+lasted(end.Sub(alert.FirstSeen)))
			}
			switch label := collapse(oneLine(alert.AcknowledgedBy)); {
			case label != "":
				lines = append(lines, "Acknowledged by "+label)
			case !alert.AcknowledgedAt.IsZero():
				lines = append(lines, "Acknowledged")
			}
		}
	}
	if link := strings.TrimSpace(oneLine(message.Link)); link != "" {
		lines = append(lines, "", link)
	}
	return strings.Join(lines, "\n") + "\n"
}

// since is when an alert began, in UTC and, when the channel has a time
// zone of its own, there too.
func since(at time.Time, zone string) string {
	text := at.UTC().Format("2006-01-02 15:04") + " UTC"
	if zone == "" || zone == "UTC" || zone == "Etc/UTC" {
		return text
	}
	location, err := time.LoadLocation(zone)
	if err != nil {
		return text
	}
	return text + " (" + at.In(location).Format("2006-01-02 15:04") + " " + zone + ")"
}

// lasted is how long an alert lasted, as "2 h 14 min".
func lasted(duration time.Duration) string {
	minutes := int64(duration / time.Minute)
	hours, days := minutes/60, minutes/(24*60)
	switch {
	case minutes < 1:
		return "under a minute"
	case hours < 1:
		return strconv.FormatInt(minutes, 10) + " min"
	case days < 1:
		return joinUnits(hours, "h", minutes%60, "min")
	default:
		return joinUnits(days, "d", hours%24, "h")
	}
}

// joinUnits says a count of two units, as "2 h 14 min" or "2 h".
func joinUnits(big int64, bigUnit string, small int64, smallUnit string) string {
	text := strconv.FormatInt(big, 10) + " " + bigUnit
	if small > 0 {
		text += " " + strconv.FormatInt(small, 10) + " " + smallUnit
	}
	return text
}

// collapse trims text and makes its runs of spaces one.
func collapse(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// oneLine makes text one line: line breaks and other control characters
// become spaces.
func oneLine(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
}

// truncate cuts text to at most limit characters, the last of them "…"
// when it is cut.
func truncate(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit-1]) + "…"
}
