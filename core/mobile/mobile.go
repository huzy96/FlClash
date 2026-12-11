//go:build android

// Every callback returns an error so that gobind clears a Java exception and
// hands it over as that error; a method without one leaves the exception
// pending, and the next JNI call on that thread aborts the process.
package mobile

import (
	"core"
	_ "core/timezone"
)

type ResultHandler interface {
	OnResult(data []byte) error
}

type TunHandler interface {
	Protect(fd int32) (bool, error)
	ResolveUid(protocol int32, source, target string) (int32, error)
	ResolvePackage(uid int32) (string, error)
}

type tunCallbacks struct {
	handler TunHandler
}

func (c tunCallbacks) Protect(fd int) bool {
	protected, err := c.handler.Protect(int32(fd))
	return err == nil && protected
}

func (c tunCallbacks) ResolveUid(protocol int, source, target string) int {
	uid, err := c.handler.ResolveUid(int32(protocol), source, target)
	if err != nil {
		return -1
	}
	return int(uid)
}

func (c tunCallbacks) ResolvePackage(uid int) string {
	packageName, err := c.handler.ResolvePackage(int32(uid))
	if err != nil {
		return ""
	}
	return packageName
}

func InvokeMethod(data string, handler ResultHandler) {
	core.InvokeMethod(data, func(result []byte) {
		_ = handler.OnResult(result)
	})
}

func StartTun(fd int32, handler TunHandler, stack, address, dns, options string) bool {
	return core.StartTun(tunCallbacks{handler}, int(fd), stack, address, dns, options)
}

func QuickSetup(initParams, setupParams string, handler ResultHandler) {
	core.QuickSetup(initParams, setupParams, func(message string) {
		_ = handler.OnResult([]byte(message))
	})
}

func SetEventListener(handler ResultHandler) {
	if handler == nil {
		core.SetEventListener(nil)
		return
	}
	core.SetEventListener(func(data []byte) {
		_ = handler.OnResult(data)
	})
}

// ScriptNotificationHandler is how the app posts a script's $notification;
// the method returns an error so gobind clears any Java exception.
type ScriptNotificationHandler interface {
	Post(title, subtitle, body, openURL, clipboard string) error
}

// SetScriptNotificationHandler attaches the app's poster; nil detaches it,
// after which $notification.post reports false to the script.
func SetScriptNotificationHandler(handler ScriptNotificationHandler) {
	core.SetScriptPoster(func(n core.ScriptNotification) error {
		if handler == nil {
			return nil
		}
		return handler.Post(n.Title, n.Subtitle, n.Body, n.OpenURL, n.Clipboard)
	})
}

// HandleScriptNotificationAction delivers a notification tap payload (JSON)
// to scripts subscribed to the notification event.
func HandleScriptNotificationAction(payload string) {
	core.DispatchScriptNotificationAction(payload)
}

func StopTun() {
	core.StopTun()
}

func StartListener() {
	core.StartListener()
}

func StopListener() {
	core.StopListener()
}

func ForceGC() {
	core.ForceGC()
}

func SetMitmPressure(level int32) {
	core.SetMitmPressure(level)
}

func UpdateDns(value string) {
	core.UpdateDns(value)
}

func ResetNetwork() {
	core.ResetNetwork()
}

func GetTraffic(onlyStatisticsProxy bool) string {
	return core.GetTraffic(onlyStatisticsProxy)
}

func GetTotalTraffic(onlyStatisticsProxy bool) string {
	return core.GetTotalTraffic(onlyStatisticsProxy)
}
