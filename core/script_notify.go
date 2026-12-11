package core

import (
	"encoding/json"

	"core/script"

	"github.com/metacubex/mihomo/log"
)

// ScriptNotification is one $notification.post payload, exported for the
// mobile binding.
type ScriptNotification = script.Notification

// SetScriptPoster registers the app's notification poster; a nil poster
// detaches it, after which $notification.post reports false to scripts.
func SetScriptPoster(poster func(ScriptNotification) error) {
	setScriptPoster(poster)
}

// DispatchScriptNotificationAction delivers a notification tap payload
// (JSON object) to the scripts subscribed to the notification event.
func DispatchScriptNotificationAction(payload string) {
	if payload == "" {
		dispatchScriptNotificationEvent(nil)
		return
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(payload), &data); err != nil {
		log.Warnln("[script] notification action payload is not a JSON object: %v", err)
		dispatchScriptNotificationEvent(nil)
		return
	}
	dispatchScriptNotificationEvent(data)
}
