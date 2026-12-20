package cdp

import (
	"runtime"
	"strings"
)

// KeyParams builds CDP `Input.dispatchKeyEvent` parameters for W3C `key` + `code` + `modifiers`.
// Note: Vantaloom's `MODIFIER` bitmask (`alt=1, ctrl=2, meta=4, shift=8`) matches CDP's bitmask 1:1!
func KeyParams(action string, key string, code string, modifiers uint32) map[string]any {
	evType := "keyDown"
	if action == "up" {
		evType = "keyUp"
	} else if len(key) > 1 {
		evType = "rawKeyDown"
	}

	vk := virtualKeyCode(key, code)
	params := map[string]any{
		"type":                  evType,
		"key":                   key,
		"code":                  code,
		"modifiers":             modifiers,
		"windowsVirtualKeyCode": vk,
		"nativeVirtualKeyCode":  vk,
	}

	// Printable Enter/Tab text generation when pressed without Ctrl/Meta
	if action != "up" && (modifiers&(2|4)) == 0 {
		switch key {
		case "Enter":
			params["type"] = "keyDown"
			params["text"] = "\r"
			params["unmodifiedText"] = "\r"
		}
	}

	// Editing commands for Ctrl/Cmd shortcuts inside headless Chromium across Win/Linux/macOS
	if action != "up" && (modifiers&(2|4)) != 0 {
		lower := strings.ToLower(key)
		shift := (modifiers & 8) != 0
		switch lower {
		case "a":
			params["commands"] = []string{"selectAll"}
		case "z":
			if shift {
				params["commands"] = []string{"redo"}
			} else {
				params["commands"] = []string{"undo"}
			}
		case "y":
			if runtime.GOOS != "darwin" {
				params["commands"] = []string{"redo"}
			}
		case "x":
			params["commands"] = []string{"cut"}
		}
	}
	return params
}

func virtualKeyCode(key string, code string) int {
	switch key {
	case "Backspace":
		return 8
	case "Tab":
		return 9
	case "Enter":
		return 13
	case "Shift":
		return 16
	case "Control":
		return 17
	case "Alt":
		return 18
	case "Escape":
		return 27
	case " ":
		return 32
	case "PageUp":
		return 33
	case "PageDown":
		return 34
	case "End":
		return 35
	case "Home":
		return 36
	case "ArrowLeft":
		return 37
	case "ArrowUp":
		return 38
	case "ArrowRight":
		return 39
	case "ArrowDown":
		return 40
	case "Insert":
		return 45
	case "Delete":
		return 46
	case "Meta":
		return 91
	case "F1":
		return 112
	case "F2":
		return 113
	case "F3":
		return 114
	case "F4":
		return 115
	case "F5":
		return 116
	case "F6":
		return 117
	case "F7":
		return 118
	case "F8":
		return 119
	case "F9":
		return 120
	case "F10":
		return 121
	case "F11":
		return 122
	case "F12":
		return 123
	}

	if strings.HasPrefix(code, "Key") && len(code) == 4 {
		c := code[3]
		if c >= 'A' && c <= 'Z' {
			return int(c)
		}
	}
	if strings.HasPrefix(code, "Digit") && len(code) == 6 {
		c := code[5]
		if c >= '0' && c <= '9' {
			return int(c)
		}
	}
	if len(key) == 1 {
		ch := strings.ToUpper(key)[0]
		if (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			return int(ch)
		}
	}
	return 0
}
