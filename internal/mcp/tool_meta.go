package mcp

import "encoding/json"

// readOnlyTools lists tools that only observe device/network state and do not
// intentionally change the device, app, or transport. They are safe to execute
// concurrently inside one JSON-RPC batch. Arbitrary CDP commands and capture
// instrumentation are deliberately treated as writes.
var readOnlyTools = map[string]bool{
	"phone_status":             true,
	"phone_device_info":        true,
	"phone_ui_tree":            true,
	"phone_screenshot":         true,
	"phone_wait_for":           true,
	"phone_foreground_app":     true,
	"phone_list_apps":          true,
	"phone_clipboard_get":      true,
	"phone_notifications_list": true,
	"cdp_list_sockets":         true,
	"cdp_status":               true,
	"cdp_list_targets":         true,
}

func isToolReadOnly(name string) bool {
	return readOnlyTools[name]
}

// guiProfileTools is the compact high-frequency profile used by GUI agents.
// It intentionally excludes eCapture, CDP, clipboard, notification, LSPosed
// and other low-level maintenance tools to keep the first-turn context small.
var guiProfileTools = map[string]bool{
	"phone_status":           true,
	"phone_ui_tree":          true,
	"phone_screenshot":       true,
	"phone_tap":              true,
	"phone_swipe":            true,
	"phone_keyevent":         true,
	"phone_tap_and_type":     true,
	"phone_tap_node":         true,
	"phone_wait_for":         true,
	"phone_launch_app":       true,
	"phone_vdisplay_create":  true,
	"phone_vdisplay_destroy": true,
}

func toolVisibleInProfile(profile, name string) bool {
	if profile != "gui" {
		return true
	}
	return guiProfileTools[name]
}

func toolDefinitionsForProfile(profile string) []map[string]any {
	all := toolDefinitions()
	out := make([]map[string]any, 0, len(all))
	for _, td := range all {
		name, _ := td["name"].(string)
		if !toolVisibleInProfile(profile, name) {
			continue
		}
		td["annotations"] = map[string]any{"readOnlyHint": isToolReadOnly(name)}
		out = append(out, td)
	}
	return out
}

// toolCallIsReadOnly reports whether a JSON-RPC request is a read-only
// tools/call. Non-tool methods are serialized with writes.
func toolCallIsReadOnly(req rpcRequest) bool {
	if req.Method != "tools/call" {
		return false
	}
	var params struct {
		Name string `json:"name"`
	}
	if len(req.Params) == 0 {
		return false
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return false
	}
	return isToolReadOnly(params.Name)
}
