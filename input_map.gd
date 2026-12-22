# The project's warning settings apply here too, and may turn warnings into errors.
@warning_ignore_start("untyped_declaration", "inferred_declaration", "unsafe_property_access", "unsafe_method_access",
		"unsafe_cast", "unsafe_call_argument", "return_value_discarded", "integer_division")
extends RefCounted
## Describes input actions, and turns key names into what project.godot stores.

const MOUSE := {"left": MOUSE_BUTTON_LEFT, "right": MOUSE_BUTTON_RIGHT, "middle": MOUSE_BUTTON_MIDDLE,
		"wheel_up": MOUSE_BUTTON_WHEEL_UP, "wheel_down": MOUSE_BUTTON_WHEEL_DOWN,
		"wheel_left": MOUSE_BUTTON_WHEEL_LEFT, "wheel_right": MOUSE_BUTTON_WHEEL_RIGHT,
		"back": MOUSE_BUTTON_XBUTTON1, "forward": MOUSE_BUTTON_XBUTTON2}
const PAD := {"a": JOY_BUTTON_A, "b": JOY_BUTTON_B, "x": JOY_BUTTON_X, "y": JOY_BUTTON_Y,
		"start": JOY_BUTTON_START, "back": JOY_BUTTON_BACK, "guide": JOY_BUTTON_GUIDE,
		"lb": JOY_BUTTON_LEFT_SHOULDER, "rb": JOY_BUTTON_RIGHT_SHOULDER,
		"ls": JOY_BUTTON_LEFT_STICK, "rs": JOY_BUTTON_RIGHT_STICK,
		"up": JOY_BUTTON_DPAD_UP, "down": JOY_BUTTON_DPAD_DOWN,
		"left": JOY_BUTTON_DPAD_LEFT, "right": JOY_BUTTON_DPAD_RIGHT}
const RIGHT_STICK := {"left": [JOY_AXIS_RIGHT_X, -1.0], "right": [JOY_AXIS_RIGHT_X, 1.0],
		"up": [JOY_AXIS_RIGHT_Y, -1.0], "down": [JOY_AXIS_RIGHT_Y, 1.0]}
const STICK := {"left": [JOY_AXIS_LEFT_X, -1.0], "right": [JOY_AXIS_LEFT_X, 1.0],
		"up": [JOY_AXIS_LEFT_Y, -1.0], "down": [JOY_AXIS_LEFT_Y, 1.0]}


func run(request: Dictionary) -> Dictionary:
	if request.keys.is_empty():
		var actions := {}
		var changed := ConfigFile.new()
		changed.load("res://project.godot")
		for action in InputMap.get_actions():
			# Godot's own ui_ actions are listed only once the project changes them.
			if not String(action).begins_with("spatial_editor") and (not String(action).begins_with("ui_") or changed.has_section_key("input", action)):
				actions[String(action)] = InputMap.action_get_events(action).map(_name_of)
		return {"actions": actions}
	var events := []
	for key: String in request.keys:
		var event := make(key)
		if event == null:
			return {"error": unknown(key)}
		events.append(event)
	return {"stored": var_to_str({"deadzone": 0.2, "events": events}), "keys": events.map(_name_of)}


static func unknown(key: String) -> String:
	return "unknown key '%s'; use names like Space, W, Left, Shift, Escape, mouse:%s, pad:%s, stick:%s or rstick: for the right stick" % [
			key, "|".join(MOUSE.keys()), "|".join(PAD.keys()), "|".join(STICK.keys())]


## The event a binding stores. Device -1 means any keyboard, mouse or gamepad.
static func make(key: String) -> InputEvent:
	var kind := key.get_slice(":", 0).to_lower()
	var name := key.get_slice(":", 1).to_lower()
	if kind == "mouse" and MOUSE.has(name):
		var mouse := InputEventMouseButton.new()
		mouse.device = -1
		mouse.button_index = MOUSE[name]
		return mouse
	if kind == "pad" and PAD.has(name):
		var button := InputEventJoypadButton.new()
		button.device = -1
		button.button_index = PAD[name]
		return button
	if kind in ["stick", "rstick"] and STICK.has(name):
		var axis: Array = (STICK if kind == "stick" else RIGHT_STICK)[name]
		var motion := InputEventJoypadMotion.new()
		motion.device = -1
		motion.axis = axis[0]
		motion.axis_value = axis[1]
		return motion
	var code := OS.find_keycode_from_string(key)
	if code == KEY_NONE:
		return null
	var event := InputEventKey.new()
	event.device = -1
	# Physical, like the editor's default: WASD stays in place on any layout.
	event.physical_keycode = code
	return event


func _name_of(event: InputEvent) -> String:
	if event is InputEventKey:
		return OS.get_keycode_string(event.physical_keycode if event.physical_keycode != KEY_NONE else event.keycode)
	if event is InputEventMouseButton and MOUSE.find_key(event.button_index) != null:
		return "mouse:" + MOUSE.find_key(event.button_index)
	if event is InputEventJoypadButton and PAD.find_key(event.button_index) != null:
		return "pad:" + PAD.find_key(event.button_index)
	if event is InputEventJoypadMotion:
		for name: String in STICK:
			if STICK[name][0] == event.axis and STICK[name][1] == signf(event.axis_value):
				return "stick:" + name
			if RIGHT_STICK[name][0] == event.axis and RIGHT_STICK[name][1] == signf(event.axis_value):
				return "rstick:" + name
	return event.as_text()
