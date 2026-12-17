extends SceneTree
## gdpilot in-game runner. Injected with --script; never copied into a project.
## Reads a scenario from $GDPILOT_SCENARIO, writes a result to $GDPILOT_RESULT.

const PROTOCOL := 1
const MAX_DEPTH := 8
const MAX_ERRORS := 100


class ErrorLog extends Logger:
	var lock := Mutex.new()
	var items: Array[Dictionary] = []
	var dropped := 0
	var tick := -1

	func _log_error(_function: String, file: String, line: int, code: String, rationale: String,
			_editor_notify: bool, error_type: int, backtraces: Array[ScriptBacktrace]) -> void:
		var at := "%s:%d" % [file, line]
		for trace in backtraces:
			if trace.get_frame_count() > 0:
				at = "%s:%d" % [trace.get_frame_file(0), trace.get_frame_line(0)]
				break
		lock.lock()
		if items.size() < MAX_ERRORS:
			items.append({
				"tick": tick,
				"kind": ["error", "warning", "script", "shader"][clampi(error_type, 0, 3)],
				"message": rationale if not rationale.is_empty() else code,
				"at": at,
			})
		else:
			dropped += 1
		lock.unlock()


var scenario: Dictionary
var errors := ErrorLog.new()
var tick := 0
var frames := 0
var total := 0
var events: Dictionary = {}      # tick -> Array of input Callables
var expects: Array[Dictionary] = []
var expect_results: Array[Dictionary] = []
var trace: Array[Dictionary] = []
var hashes: Array[String] = []
var dump: Dictionary = {}
var property_cache: Dictionary = {}
var hashing := false
var seen: Dictionary = {}
var written := false
var status := "quit_early"


func _init() -> void:
	OS.add_logger(errors)
	scenario = JSON.parse_string(FileAccess.get_file_as_string(OS.get_environment("GDPILOT_SCENARIO")))
	total = int(scenario.ticks)
	# Seeded before autoloads are created, so their _ready is covered too.
	seed(int(scenario.seed))


func _initialize() -> void:
	root.tree_entered.connect(_resize_window, CONNECT_ONE_SHOT)
	var path: String = scenario.get("scene", "")
	if path.is_empty():
		path = ProjectSettings.get_setting("application/run/main_scene", "")
	var packed := load(path) as PackedScene if ResourceLoader.exists(path) else null
	if packed == null:
		_finish("scene_failed")
		quit()
		return
	var scene := packed.instantiate()
	root.add_child(scene)
	current_scene = scene
	for step: Dictionary in scenario.get("steps", []):
		_schedule(step)


## The headless window is 64x64, which breaks UI layout and clicks. A size set
## before the root enters the tree is overwritten, so this waits for that.
func _resize_window() -> void:
	root.size = Vector2i(
			ProjectSettings.get_setting("display/window/size/viewport_width", 1152),
			ProjectSettings.get_setting("display/window/size/viewport_height", 648))


func _schedule(step: Dictionary) -> void:
	var at := int(step.at)
	var hold := int(step.get("for", 2))
	if step.has("expect"):
		expects.append(step)
	elif step.has("press"):
		_on(at, _action.bind(step.press, true))
	elif step.has("release"):
		_on(at, _action.bind(step.release, false))
	elif step.has("tap"):
		_on(at, _action.bind(step.tap, true))
		_on(at + hold, _action.bind(step.tap, false))
	elif step.has("key"):
		_on(at, _key.bind(step.key, true))
		_on(at + hold, _key.bind(step.key, false))
	elif step.has("click"):
		_on(at, _mouse.bind(step.click, true))
		_on(at + hold, _mouse.bind(step.click, false))


func _on(at: int, what: Callable) -> void:
	events.get_or_add(at, []).append(what)


func _send(event: InputEvent) -> void:
	Input.parse_input_event(event)
	Input.flush_buffered_events()


func _action(action: String, pressed: bool) -> void:
	if not InputMap.has_action(action):
		push_error("gdpilot: unknown input action '%s'" % action)
		return
	var event := InputEventAction.new()
	event.action = action
	event.pressed = pressed
	event.strength = 1.0 if pressed else 0.0
	_send(event)


func _key(key: String, pressed: bool) -> void:
	var code := OS.find_keycode_from_string(key)
	if code == KEY_NONE:
		push_error("gdpilot: unknown key '%s'" % key)
		return
	var event := InputEventKey.new()
	event.keycode = code
	event.physical_keycode = code
	event.pressed = pressed
	_send(event)


## "text:Start" finds a visible control by its exact text; code-built UI often
## has only generated names. Anything else is a node path.
func _control(target: String) -> Control:
	if not target.begins_with("text:"):
		return _node(target) as Control
	var wanted := target.trim_prefix("text:")
	var fallback: Control = null
	for control: Control in root.find_children("*", "Control", true, false):
		if control.is_visible_in_tree() and "text" in control and control.get("text") == wanted:
			if control is BaseButton:
				return control
			if fallback == null:
				fallback = control
	return fallback


func _mouse(target: Variant, pressed: bool) -> void:
	var position: Vector2
	if target is String:
		var control := _control(target)
		if control == null:
			push_error("gdpilot: no visible Control matches click target '%s'" % target)
			return
		position = control.get_global_transform_with_canvas() * (control.size / 2.0)
	else:
		position = Vector2(target[0], target[1])
	var motion := InputEventMouseMotion.new()
	motion.position = position
	motion.global_position = position
	_send(motion)
	var event := InputEventMouseButton.new()
	event.button_index = MOUSE_BUTTON_LEFT
	event.button_mask = MOUSE_BUTTON_MASK_LEFT if pressed else 0
	event.position = position
	event.global_position = position
	event.pressed = pressed
	_send(event)


## Runs before any node's _physics_process. Here `tick` ticks have completed.
func _physics_process(_delta: float) -> bool:
	if written:
		return true
	errors.tick = tick
	_check_expects()
	if scenario.hash and tick % int(scenario.hash_every) == 0:
		_checkpoint()
	if tick == int(scenario.get("dump_at", -1)):
		dump = _state()
	var every := int(scenario.get("watch_every", 10))
	if scenario.has("watch") and tick % every == 0:
		_sample()
	if tick >= total:
		_finish("completed")
		return true
	for what: Callable in events.get(tick, []):
		what.call()
	tick += 1
	return false


func _process(_delta: float) -> bool:
	frames += 1
	# A game that sets Engine.time_scale to 0 stops physics ticks for good.
	if not written and frames > total * 20 + 600:
		_finish("stalled")
	return written


func _finalize() -> void:
	if not written:
		_finish(status)


func _node(path: String) -> Node:
	if path.begins_with("/"):
		return root.get_node_or_null(path)
	return current_scene.get_node_or_null(path) if current_scene != null else null


## Returns [found, value or reason].
func _read(spec: String) -> Array:
	var path := NodePath(spec)
	var node := _node(String(path.get_concatenated_names()) if not spec.begins_with("/")
			else "/" + String(path.get_concatenated_names()).trim_prefix("/"))
	if node == null:
		return [false, "node not found"]
	if path.get_subname_count() == 0:
		return [true, node.name]
	if not (path.get_subname(0) in node):
		return [false, "property '%s' not found on %s" % [path.get_subname(0), node.get_class()]]
	return [true, node.get_indexed(NodePath(":" + String(path.get_concatenated_subnames())))]


func _check_expects() -> void:
	var open: Array[Dictionary] = []
	for step in expects:
		var at := int(step.at)
		if tick < at:
			open.append(step)
			continue
		var found := _read(step.expect)
		var op: String = step.op
		var ok: bool
		if op == "exists" or op == "missing":
			ok = found[0] == (op == "exists")
		else:
			ok = found[0] and _compare(_plain(found[1]), op, step.get("value"))
		if not ok and tick < at + int(step.get("within", 0)):
			open.append(step)
			continue
		var result := {"index": int(step.index), "ok": ok, "tick": tick}
		if found[0]:
			result.actual = _plain(found[1])
		elif not ok:
			result.reason = found[1]
		expect_results.append(result)
	expects = open


func _is_number(value: Variant) -> bool:
	return value is int or value is float


func _equal(a: Variant, b: Variant) -> bool:
	if _is_number(a) and _is_number(b):
		return is_equal_approx(a, b)
	if a is Array and b is Array:
		if a.size() != b.size():
			return false
		for i in a.size():
			if not _equal(a[i], b[i]):
				return false
		return true
	return typeof(a) == typeof(b) and a == b


func _compare(actual: Variant, op: String, wanted: Variant) -> bool:
	if op == "==":
		return _equal(actual, wanted)
	if op == "!=":
		return not _equal(actual, wanted)
	if not (_is_number(actual) and _is_number(wanted)):
		return false
	match op:
		"<": return actual < wanted
		"<=": return actual <= wanted
		">": return actual > wanted
		">=": return actual >= wanted
	return false


func _sample() -> void:
	var values := {}
	for spec: String in scenario.watch:
		var found := _read(spec)
		values[spec] = _plain(found[1]) if found[0] else null
	trace.append({"tick": tick, "values": values})


## Converts any Variant to something JSON can hold, dropping object identity.
func _plain(value: Variant, depth := 0) -> Variant:
	if depth > MAX_DEPTH:
		return "<deep>"
	match typeof(value):
		TYPE_NIL, TYPE_BOOL, TYPE_INT, TYPE_STRING:
			return value
		TYPE_FLOAT:
			return value if is_finite(value) else str(value)
		TYPE_STRING_NAME, TYPE_NODE_PATH:
			return String(value)
		TYPE_VECTOR2, TYPE_VECTOR2I:
			return [value.x, value.y]
		TYPE_VECTOR3, TYPE_VECTOR3I:
			return [value.x, value.y, value.z]
		TYPE_COLOR:
			return [value.r, value.g, value.b, value.a]
		TYPE_OBJECT:
			return _plain_object(value, depth)
		TYPE_RID, TYPE_CALLABLE, TYPE_SIGNAL:
			return "<%s>" % type_string(typeof(value))
		TYPE_DICTIONARY:
			var out := {}
			for key: Variant in value:
				out[str(_plain(key, depth + 1))] = _plain(value[key], depth + 1)
			return out
	if typeof(value) >= TYPE_ARRAY:
		var out := []
		for item: Variant in value:
			out.append(_plain(item, depth + 1))
		return out
	return var_to_str(value)


## While hashing, scripted non-node objects are opened up, each at most once:
## games often keep their real state in RefCounted models.
func _plain_object(value: Variant, depth: int) -> Variant:
	if not is_instance_valid(value):
		return null
	var label := "<%s>" % value.get_class()
	if not hashing or value is Node or value is Script or value.get_script() == null:
		return label
	if seen.has(value.get_instance_id()):
		return label
	seen[value.get_instance_id()] = true
	var out := {}
	for property in _properties(value):
		out[String(property)] = _plain(value.get(property), depth + 1)
	return out


func _checkpoint() -> void:
	var context := HashingContext.new()
	context.start(HashingContext.HASH_SHA256)
	context.update(var_to_bytes(_state()))
	hashes.append(context.finish().hex_encode().left(16))


## Simulation state: transforms, velocities and script variables of every node.
func _state() -> Dictionary:
	var out := {}
	hashing = true
	seen.clear()
	_collect(root, out)
	hashing = false
	for pattern: String in scenario.get("ignore_state", []):
		for key: String in out.keys():
			if key.match(pattern):
				out.erase(key)
	return out


func _collect(node: Node, out: Dictionary) -> void:
	var path := String(node.get_path())
	for property in _properties(node):
		out[path + ":" + property] = _plain(node.get(property))
	for child in node.get_children(true):
		_collect(child, out)


func _properties(node: Object) -> Array:
	var script: Script = node.get_script()
	var key := "%s|%d" % [node.get_class(), script.get_instance_id() if script else 0]
	if property_cache.has(key):
		return property_cache[key]
	var names: Array[StringName] = []
	for candidate: StringName in [&"transform", &"size", &"velocity", &"linear_velocity", &"angular_velocity"]:
		if candidate in node:
			names.append(candidate)
	if script:
		for property in node.get_property_list():
			if property.usage & PROPERTY_USAGE_SCRIPT_VARIABLE:
				names.append(property.name)
	property_cache[key] = names
	return names


func _finish(how: String) -> void:
	written = true
	for step in expects:
		expect_results.append({"index": int(step.index), "ok": false, "tick": tick,
				"reason": "run ended before this was settled"})
	errors.lock.lock()
	var result := {
		"protocol": PROTOCOL,
		"status": how,
		"ticks": tick,
		"physics_tps": Engine.physics_ticks_per_second,
		"expects": expect_results,
		"errors": errors.items,
		"errors_dropped": errors.dropped,
		"trace": trace,
		"hashes": hashes,
		"dump": dump,
	}
	errors.lock.unlock()
	var file := FileAccess.open(OS.get_environment("GDPILOT_RESULT"), FileAccess.WRITE)
	file.store_string(JSON.stringify(result, "", false, true))
	file.close()
