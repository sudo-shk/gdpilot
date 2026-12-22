# The project's warning settings apply here too, and may turn warnings into errors.
@warning_ignore_start("untyped_declaration", "inferred_declaration", "unsafe_property_access", "unsafe_method_access",
		"unsafe_cast", "unsafe_call_argument", "return_value_discarded", "integer_division")
extends SceneTree
## gdpilot in-game runner. Injected with --script; never copied into a project.
## Reads a scenario from $GDPILOT_SCENARIO, writes a result to $GDPILOT_RESULT.

const PROTOCOL := 3
const MAX_DEPTH := 8
const MAX_ERRORS := 500
const WARM_UP_FRAMES := 10  # drawn before a screenshot when frames were skipped
const PROGRESS_MSEC := 1000  # how often a headless run leaves its progress behind


class ErrorLog extends Logger:
	var lock := Mutex.new()
	var items: Array[Dictionary] = []
	var dropped := 0
	var tick := -1
	var target := ""

	func _log_error(_function: String, file: String, line: int, code: String, rationale: String,
			_editor_notify: bool, error_type: int, backtraces: Array[ScriptBacktrace]) -> void:
		var at := "%s:%d" % [file, line]
		if not file.begins_with("res://"):
			at = _project_frame(backtraces)
		lock.lock()
		if items.size() < MAX_ERRORS:
			items.append({
				"tick": tick,
				"kind": ["error", "warning", "script", "shader"][clampi(error_type, 0, 3)],
				"message": rationale if not rationale.is_empty() else code,
				"at": at,
				"target": target,
			})
		else:
			dropped += 1
		lock.unlock()

	## The innermost frame in project code; engine and runner frames don't help.
	func _project_frame(backtraces: Array[ScriptBacktrace]) -> String:
		for backtrace in backtraces:
			for i in backtrace.get_frame_count():
				if backtrace.get_frame_file(i).begins_with("res://"):
					return "%s:%d" % [backtrace.get_frame_file(i), backtrace.get_frame_line(i)]
		return ""


var scenario: Dictionary
var errors := ErrorLog.new()
var tick := 0
var frames := 0
var total := 0
var events: Dictionary = {}      # tick -> Array of input Callables
var expects: Array[Dictionary] = []
var shots: Array[String] = []  # screenshots saved
var shots_pending := 0
var follow_ups: Array[Dictionary] = []  # `then` steps of what just came true
var waiting: Array[Dictionary] = []  # inputs with a `when` that has not come true
var expect_results: Array[Dictionary] = []
var trace: Array[Dictionary] = []
var hashes: Array[String] = []
var dump: Dictionary = {}
var inspection: Dictionary = {}
var edited: Dictionary = {}
var property_cache: Dictionary = {}
var hashing := false
var seen: Dictionary = {}
var written := false
var progress_msec := 0  # when the progress was last written
var status := "quit_early"
var mouse_at: Variant = null  # where the last input put the mouse
var mouse_buttons := 0  # the mask of mouse buttons inputs hold down
var keys_down: Dictionary = {}  # keycodes inputs hold down, for modifiers

# Live: a person plays in a window. Recording: their input becomes steps.
var live := false
var recording := false
var recorded: Array[Dictionary] = []
var held: Dictionary = {}  # input name -> its step, until it is let go
var axes: Dictionary = {}  # axis name -> last recorded value
var skipped: Dictionary = {}  # input that steps cannot express -> count
var recorded_mouse: Variant = null  # where the recorded input left the mouse
var closed := false  # the player closed the window
var started_usec := 0
var input_names: GDScript
var setter: RefCounted  # scene_edit.gd, once something is set

# Rendered runs draw only the frames that something needs, which is much faster.
var lazy := false
var draw_nodes := 0  # nodes in the tree that only work while frames are drawn
var undrawn := 0  # frames skipped since the last one drawn

const AXES := {JOY_AXIS_LEFT_X: "left_x", JOY_AXIS_LEFT_Y: "left_y", JOY_AXIS_RIGHT_X: "right_x",
		JOY_AXIS_RIGHT_Y: "right_y", JOY_AXIS_TRIGGER_LEFT: "lt", JOY_AXIS_TRIGGER_RIGHT: "rt"}
const MODIFIERS := {KEY_SHIFT: "shift_pressed", KEY_CTRL: "ctrl_pressed", KEY_ALT: "alt_pressed", KEY_META: "meta_pressed"}


func _init() -> void:
	OS.add_logger(errors)
	scenario = JSON.parse_string(FileAccess.get_file_as_string(OS.get_environment("GDPILOT_SCENARIO")))
	live = scenario.get("live", false)
	recording = live and scenario.get("record", false)
	input_names = load(get_script().resource_path.get_base_dir().path_join("input_map.gd"))
	total = int(scenario.ticks) if not live else 1 << 60
	OS.delay_usec(int(scenario.get("delay_usec", 0)))
	# Seeded before autoloads are created, so their _ready is covered too.
	seed(int(scenario.seed))


func _initialize() -> void:
	if DisplayServer.get_name() == "headless":
		root.tree_entered.connect(_resize_window, CONNECT_ONE_SHOT)
	if scenario.has("edit"):
		var editor: RefCounted = load(get_script().resource_path.get_base_dir().path_join("scene_edit.gd")).new()
		editor.errors = errors
		editor.plain = _plain
		edited = editor.run(scenario.edit)
		_finish("completed")
		quit()
		return
	if scenario.has("input"):
		edited = load(get_script().resource_path.get_base_dir().path_join("input_map.gd")).new().run(scenario.input)
		_finish("completed")
		quit()
		return
	if scenario.has("check"):
		_check_files(scenario.check)
		_finish("completed")
		quit()
		return
	var path: String = scenario.get("scene", "")
	if path.is_empty():
		path = ProjectSettings.get_setting("application/run/main_scene", "")
	var packed := load(path) as PackedScene if ResourceLoader.exists(path) else null
	if packed == null:
		_finish("scene_failed")
		quit()
		return
	if live:
		root.close_requested.connect(func() -> void: closed = true)
	if recording:
		_start_recording()
	if not live and DisplayServer.get_name() != "headless" and not scenario.get("draw_every_frame", false):
		lazy = true
		for node: Node in root.find_children("*", "", true, false):
			_count_draw_node(node, 1)
		node_added.connect(_count_draw_node.bind(1))
		node_removed.connect(_count_draw_node.bind(-1))
	var scene := packed.instantiate()
	if not _set_at_start(scene):
		_finish("set_failed")
		scene.free()
		quit()
		return
	root.add_child(scene)
	current_scene = scene
	for step: Dictionary in scenario.get("steps", []):
		_schedule(step)


## The replay runs headless at the project's viewport size, so the window shows
## the game at that size too, scaled to fit, and input is recorded in its pixels.
func _start_recording() -> void:
	if root.content_scale_mode == Window.CONTENT_SCALE_MODE_DISABLED:
		root.content_scale_mode = Window.CONTENT_SCALE_MODE_CANVAS_ITEMS
	root.content_scale_size = Vector2i(
			ProjectSettings.get_setting("display/window/size/viewport_width", 1152),
			ProjectSettings.get_setting("display/window/size/viewport_height", 648))
	root.content_scale_aspect = Window.CONTENT_SCALE_ASPECT_KEEP
	root.window_input.connect(_record)
	# Godot lets go of everything held when the window loses focus.
	root.focus_exited.connect(func() -> void:
		for input: String in held.keys():
			_hold(input, false))
	started_usec = Time.get_ticks_usec()


## Input reaches the window between ticks, so it counts for the tick that comes
## next: the tick at which a replay sends it.
func _record(event: InputEvent) -> void:
	if event.device == InputEvent.DEVICE_ID_EMULATION:
		return  # made by Godot from other input, which a replay sends again
	if event is InputEventMouse:
		event = event.xformed_by(root.get_final_transform().affine_inverse())
	if event is InputEventKey:
		if event.echo:
			return
		var code: Key = event.physical_keycode if event.physical_keycode != KEY_NONE else event.keycode
		var key_name := OS.get_keycode_string(code)
		if code == KEY_NONE or OS.find_keycode_from_string(key_name) != code:
			_skip("key " + event.as_text())
		else:
			_hold(key_name, event.pressed)
	elif event is InputEventMouseMotion:
		_record_move(event.position, event.relative)
	elif event is InputEventMouseButton:
		var button: Variant = input_names.MOUSE.find_key(event.button_index)
		if button == null:
			_skip("mouse button %d" % event.button_index)
			return
		if recorded_mouse == null or not event.position.is_equal_approx(recorded_mouse):
			_record_move(event.position, event.position - (recorded_mouse if recorded_mouse != null else event.position))
		_hold("mouse:" + button, event.pressed)
	elif event is InputEventJoypadButton:
		var button: Variant = input_names.PAD.find_key(event.button_index)
		if event.device != 0:
			_skip("gamepad %d" % (event.device + 1))
		elif button == null:
			_skip("gamepad button %d" % event.button_index)
		else:
			_hold("pad:" + button, event.pressed)
	elif event is InputEventJoypadMotion:
		if event.device != 0:
			_skip("gamepad %d" % (event.device + 1))
		elif not AXES.has(event.axis):
			_skip("gamepad axis %d" % event.axis)
		elif axes.get(AXES[event.axis]) != event.axis_value:
			axes[AXES[event.axis]] = event.axis_value
			var last: Dictionary = recorded.back() if not recorded.is_empty() else {}
			if last.get("at") == tick and last.get("axis") == AXES[event.axis]:
				last.to = event.axis_value
			else:
				recorded.append({"at": tick, "axis": AXES[event.axis], "to": event.axis_value})
	elif event is InputEventAction:
		recorded.append({"at": tick, "press" if event.pressed else "release": String(event.action)})
	else:
		_skip(event.get_class())


func _skip(what: String) -> void:
	skipped[what] = skipped.get(what, 0) + 1


## A press starts a step; letting go says how long it lasted.
func _hold(input: String, pressed: bool) -> void:
	if held.has(input):
		var step: Dictionary = held[input]
		step.for = maxi(1, tick - int(step.at))
		held.erase(input)
		if not pressed:
			return
	if pressed:
		var step := {"at": tick, "key": input}
		recorded.append(step)
		held[input] = step


## Motion in one tick becomes one move, unless other input came in between.
func _record_move(position: Vector2, relative: Vector2) -> void:
	var last: Dictionary = recorded.back() if not recorded.is_empty() else {}
	if last.get("at") == tick and last.has("move"):
		last.by = [last.by[0] + relative.x, last.by[1] + relative.y]
		last.move = [position.x, position.y]
	else:
		var from: Vector2 = recorded_mouse if recorded_mouse != null else position - relative
		recorded.append({"at": tick, "move": [position.x, position.y], "by": [relative.x, relative.y], "from": from})
	recorded_mouse = position


## The steps so far; inputs still held last until now.
func _recorded_steps() -> Array[Dictionary]:
	var out: Array[Dictionary] = []
	for step in recorded:
		var copy := step.duplicate()
		if copy.has("key") and not copy.has("for"):
			copy.for = maxi(1, tick - int(copy.at))
		if copy.has("move"):
			# Leave out what a replay works out by itself: the distance moved.
			var from: Vector2 = copy.from
			var moved := Vector2(copy.move[0], copy.move[1]) - from
			if moved.is_equal_approx(Vector2(copy.by[0], copy.by[1])):
				copy.erase("by")
			copy.erase("from")
		out.append(copy)
	return out


## The headless window is 64x64, which breaks UI layout and clicks. A size set
## before the root enters the tree is overwritten, so this waits for that.
func _resize_window() -> void:
	root.size = Vector2i(
			ProjectSettings.get_setting("display/window/size/viewport_width", 1152),
			ProjectSettings.get_setting("display/window/size/viewport_height", 648))


func _schedule(step: Dictionary) -> void:
	var at := int(step.at)
	var hold := int(step.get("for", 2))
	if step.has("when"):
		waiting.append(step)
	elif step.has("expect") or step.has("expect_quit"):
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
	elif step.has("move"):
		_on(at, _move.bind(Vector2(step.move[0], step.move[1]), step.get("by")))
	elif step.has("axis"):
		_on(at, _axis.bind(step.axis, float(step.to)))
	elif step.has("set"):
		_on(at, _set_now.bind(step.set, step.get("value")))
	elif step.has("shot"):
		shots_pending += 1
		_on(at, _shot.bind(step.shot))


## Saves the frame drawn after this tick, which shows the state the tick left.
func _shot(name: String) -> void:
	_catch_up()
	RenderingServer.frame_post_draw.connect(func() -> void:
		shots_pending -= 1
		var prefix: String = scenario.get("shot_prefix", "")
		if prefix.is_empty():
			return
		var file := prefix + name + ".png"
		var error := root.get_texture().get_image().save_png(file)
		if error != OK:
			push_error("gdpilot: could not save %s: %s" % [file, error_string(error)])
		else:
			shots.append(file), CONNECT_ONE_SHOT)


## GPU particles advance with every drawn frame, and screen notifiers fire, and
## can change the game, only when one is drawn.
func _count_draw_node(node: Node, by: int) -> void:
	if (node is GPUParticles2D or node is GPUParticles3D
			or node is VisibleOnScreenNotifier2D or node is VisibleOnScreenNotifier3D):
		draw_nodes += by


## Runs after this tick's steps. A shot, or a game that awaits frame_post_draw,
## is connected to it by now.
func _choose_drawing() -> void:
	if draw_nodes > 0:
		_catch_up()
	var needed := draw_nodes > 0 or RenderingServer.frame_post_draw.has_connections()
	RenderingServer.render_loop_enabled = needed
	undrawn = 0 if needed else undrawn + 1


## Draws a few frames unseen after a pause: shaders get the TIME they missed, and
## sub-viewports, skies and reflections, which update over several frames, settle.
func _catch_up() -> void:
	if undrawn == 0:
		return
	var missed := undrawn / float(Engine.physics_ticks_per_second)
	undrawn = 0
	for i in WARM_UP_FRAMES:
		RenderingServer.force_draw(false, missed if i == 0 else 0.0)


## Runs before the scene, and the autoloads, enter the tree and get _ready.
func _set_at_start(scene: Node) -> bool:
	var values: Dictionary = scenario.get("set", {})
	var by_node := {}
	for target: String in values:
		by_node.get_or_add(target.get_slice(":", 0), {})[target.split(":", true, 1)[1]] = values[target]
	var ok := true
	for path: String in by_node:
		# Absolute paths need a tree to look in; root is not in one yet.
		var node := scene.get_node_or_null(path) if not path.begins_with("/") else (
				root.get_node_or_null(path.trim_prefix("/root/")) if path.begins_with("/root/") else null)
		if not _give(path, node, by_node[path], scene, " at the start; for a node made later, use a set step"):
			ok = false
	return ok


func _set_now(target: String, value: Variant) -> void:
	var path := target.get_slice(":", 0)
	if recording:
		recorded.append({"at": tick, "set": target, "value": value})
	_give(path, _node(path), {target.split(":", true, 1)[1]: value}, current_scene if current_scene != null else root, "")


## Takes values as `gdpilot scene --edit` does. A value that does not hold fails the run.
func _give(path: String, node: Node, values: Dictionary, scene: Node, when: String) -> bool:
	if setter == null:
		setter = load(get_script().resource_path.get_base_dir().path_join("scene_edit.gd")).new()
		setter.errors = errors
		setter.plain = _plain
		setter.playing = true
	setter.scene_root = scene
	var problem: String
	if node == null:
		problem = "no node '%s'" % path if path.begins_with("/") else setter._missing(path)
		problem += when
	else:
		problem = setter.set_values(node, values)
	if not problem.is_empty():
		push_error("gdpilot: cannot set %s:%s: %s" % [path, ", ".join(values.keys()), problem])
	return problem.is_empty()


func _on(at: int, what: Callable) -> void:
	events.get_or_add(at, []).append(what)


func _send(event: InputEvent) -> void:
	if live and event is InputEventMouse:
		event = event.xformed_by(root.get_final_transform())  # steps are in the game's pixels, input in the window's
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


## Takes the names `gdpilot input` takes, so any binding can be tested.
func _key(key: String, pressed: bool) -> void:
	var event: InputEvent = input_names.make(key)
	if event == null:
		push_error("gdpilot: " + input_names.unknown(key))
		return
	# Bindings match any device; a real event comes from one. Keyboard and mouse
	# have their own ids since Godot 4.7, which new events start with.
	event.device = ClassDB.instantiate(event.get_class()).device
	if event is InputEventJoypadMotion:
		event.axis_value = event.axis_value if pressed else 0.0
	else:
		event.pressed = pressed
	if event is InputEventKey:
		event.keycode = event.physical_keycode
		if pressed:
			keys_down[event.keycode] = true
		else:
			keys_down.erase(event.keycode)
		_add_modifiers(event)
	elif event is InputEventMouseButton:
		_press_mouse(event, _mouse_position(), pressed)
		return
	_send(event)


## Shift, Ctrl, Alt and Meta held by other key steps, as a real keyboard reports them.
func _add_modifiers(event: InputEventWithModifiers) -> void:
	for code: Key in MODIFIERS:
		if keys_down.has(code):
			event.set(MODIFIERS[code], true)


func _mouse_position() -> Vector2:
	return mouse_at if mouse_at != null else root.get_mouse_position()


func _press_mouse(event: InputEventMouseButton, position: Vector2, pressed: bool) -> void:
	var bit := 1 << (event.button_index - 1)
	mouse_buttons = mouse_buttons | bit if pressed else mouse_buttons & ~bit
	event.button_mask = mouse_buttons
	event.position = position
	event.global_position = position
	event.pressed = pressed
	_add_modifiers(event)
	mouse_at = position
	_send(event)


## Moves the mouse. by is the motion it reports, which differs from the
## distance travelled when the game captures the mouse.
func _move(position: Vector2, by: Variant) -> void:
	var event := InputEventMouseMotion.new()
	event.position = position
	event.global_position = position
	event.relative = Vector2(by[0], by[1]) if by != null else position - _mouse_position()
	event.screen_relative = event.relative
	event.button_mask = mouse_buttons
	_add_modifiers(event)
	mouse_at = position
	_send(event)


func _axis(axis: String, value: float) -> void:
	var event := InputEventJoypadMotion.new()
	event.device = 0
	event.axis = AXES.find_key(axis)
	event.axis_value = value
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
	_move(position, null)
	var event := InputEventMouseButton.new()
	event.button_index = MOUSE_BUTTON_LEFT
	_press_mouse(event, position, pressed)


## Runs before any node's _physics_process. Here `tick` ticks have completed.
func _physics_process(_delta: float) -> bool:
	if written:
		return true
	errors.tick = tick
	# A step that comes true can start others that are due at once.
	while true:
		_check_expects()
		_fire_waiting()
		if follow_ups.is_empty():
			break
		for step in follow_ups:
			_schedule(step)
		follow_ups.clear()
	if scenario.fail_fast and expect_results.any(func(r: Dictionary) -> bool: return not r.ok):
		_finish("stopped_at_failure")
		return true
	if scenario.hash and tick % int(scenario.hash_every) == 0:
		_checkpoint()
	if scenario.dump and tick == int(scenario.get("dump_at", 0)):
		dump = _state()
	var every := int(scenario.get("watch_every", 10))
	if scenario.has("watch") and tick % every == 0:
		_sample()
	if tick >= total or (scenario.auto_end and expects.is_empty() and waiting.is_empty() and events.is_empty() and shots_pending == 0):
		if scenario.has("inspect"):
			inspection = _inspect(scenario.inspect)
		_finish("completed")
		return true
	for what: Callable in events.get(tick, []):
		what.call()
	events.erase(tick)
	if live and tick % (2 * Engine.physics_ticks_per_second) == 0:
		_write("running")  # what is kept if the game crashes or is killed
	elif not live and (tick == 0 or Time.get_ticks_msec() - progress_msec >= PROGRESS_MSEC):
		# By wall time, so fast runs barely pay for it, and a run that is killed shows how far
		# it got. Without the one at tick 0, the game never finished loading.
		progress_msec = Time.get_ticks_msec()
		_write("running")
	tick += 1
	return false


func _process(_delta: float) -> bool:
	frames += 1
	if lazy:
		_choose_drawing()
	if recording:
		# --fixed-fps makes each frame one tick, as in a replay, but runs as fast
		# as it can. A person needs real time.
		var due := started_usec + frames * 1000000 / Engine.physics_ticks_per_second
		var now := Time.get_ticks_usec()
		if due > now:
			OS.delay_usec(due - now)
	if live:
		return written
	# A game that sets Engine.time_scale to 0 stops physics ticks for good.
	if not written and frames > total * 20 + 600:
		_finish("stalled")
	return written


func _finalize() -> void:
	if written:
		return
	if live:
		_finish("closed" if closed else "game_quit")
		return
	for step in expects:
		if step.has("expect_quit") and tick >= int(step.at):
			expects.erase(step)
			_settle(step, true, [false, ""])
			_finish("quit_as_expected")
			return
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
		# Quitting ends the run, so being here means it has not happened.
		var found := [false, "the game did not quit"] if step.has("expect_quit") else _read(step.expect)
		var ok: bool = not step.has("expect_quit") and _is_met(found, step)
		if not ok and tick < at + int(step.get("within", 0)):
			open.append(step)
			continue
		_settle(step, ok, found)
	expects = open


func _is_met(found: Array, step: Dictionary) -> bool:
	if step.op == "exists" or step.op == "missing":
		return found[0] == (step.op == "exists")
	return found[0] and _compare(_plain(found[1]), step.op, step.get("value"))


func _settle(step: Dictionary, ok: bool, found: Array) -> void:
	var result := {"index": int(step.index), "ok": ok, "tick": tick}
	if found[0]:
		result.actual = _plain(found[1])
	elif not ok:
		result.reason = found[1]
	expect_results.append(result)
	if ok:
		for next: Dictionary in step.get("then", []):
			var due := next.duplicate()
			due.at = tick + int(next.at)
			follow_ups.append(due)


## Runs before this tick's inputs are sent, so a condition acts at once.
func _fire_waiting() -> void:
	var open: Array[Dictionary] = []
	for step in waiting:
		if tick < int(step.at):
			open.append(step)
			continue
		var found := _read(step.when)
		if _is_met(found, step):
			_settle(step, true, found)
			var now := step.duplicate()
			now.erase("when")
			now.at = tick
			_schedule(now)
		elif tick < int(step.at) + int(step.within):
			open.append(step)
		else:
			_settle(step, false, found)
	waiting = open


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
	# JSON numbers arrive as floats, so values are compared as above, not with ==.
	if a is Dictionary and b is Dictionary:
		if a.size() != b.size():
			return false
		for key: Variant in a:
			if not b.has(key) or not _equal(a[key], b[key]):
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
		TYPE_RECT2, TYPE_RECT2I:
			return [value.position.x, value.position.y, value.size.x, value.size.y]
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
	# The root window itself is left out: its size is the screen's, not the game's.
	for child in root.get_children(true):
		_collect(child, out)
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


## Loads every file so the engine reports what is wrong with it.
func _check_files(files: Array) -> void:
	for path: String in files:
		errors.target = path
		print("GDPILOT_CHECK ", path)
		var before := errors.items.size() + errors.dropped
		if load(path) == null and errors.items.size() + errors.dropped == before:
			push_error("failed to load")
	errors.target = ""


func _inspect(request: Dictionary) -> Dictionary:
	if not String(request.get("node", "")).is_empty():
		var node := _node(request.node)
		return {"detail": _detail(node)} if node != null else {"missing": request.node}
	var listed: Array[Dictionary] = []
	var limit := int(request.max)
	var omitted := 0
	var wanted := String(request.get("find", "")).to_lower()
	var queue: Array = [[current_scene, 0]] if current_scene != null else []
	# Autoloads, and anything else the game put beside the scene.
	for child in root.get_children():
		if child != current_scene:
			queue.append([child, 0])
	while not queue.is_empty():
		var entry: Array = queue.pop_front()
		if not wanted.is_empty() and not _matches(entry[0], wanted):
			pass
		elif listed.size() < limit:
			listed.append(_brief(entry[0], entry[1]))
		else:
			omitted += 1
		var children: Array = entry[0].get_children().map(
				func(child: Node) -> Array: return [child, entry[1] + 1])
		children.append_array(queue)
		queue = children
	var actions: Array[String] = []
	var changed := ConfigFile.new()
	changed.load("res://project.godot")
	for action in InputMap.get_actions():
		# Godot's own ui_ actions are listed only once the project changes them.
		if not String(action).begins_with("spatial_editor") and (not String(action).begins_with("ui_") or changed.has_section_key("input", action)):
			actions.append(String(action))
	return {
		"scene": current_scene.scene_file_path if current_scene != null else "",
		"viewport": _plain(root.get_visible_rect().size),
		"actions": actions,
		"controls": _controls(),
		"nodes": listed,
		"omitted": omitted,
	}


## Matches name, script file, group, or any class the node inherits from.
func _matches(node: Node, wanted: String) -> bool:
	if wanted in String(node.name).to_lower():
		return true
	var script: Script = node.get_script()
	if script != null and wanted in script.resource_path.get_file().to_lower():
		return true
	for group in node.get_groups():
		if String(group).to_lower() == wanted:
			return true
	var type := node.get_class()
	while not type.is_empty():
		if type.to_lower() == wanted:
			return true
		type = ClassDB.get_parent_class(type)
	return false


func _path_of(node: Node) -> String:
	if current_scene != null and (node == current_scene or current_scene.is_ancestor_of(node)):
		return String(current_scene.get_path_to(node))
	return String(node.get_path())


func _brief(node: Node, depth: int) -> Dictionary:
	var out := {"path": _path_of(node), "type": node.get_class(), "depth": depth}
	var script: Script = node.get_script()
	if script != null:
		out.script = script.resource_path
	if node is Node2D or node is Node3D:
		out.position = _plain(node.position)
	if "text" in node and not str(node.get("text")).is_empty():
		out.text = str(node.get("text")).left(80)
	if (node is CanvasItem or node is Node3D) and not node.visible:
		out.hidden = true
	if node is Control and node.is_visible_in_tree():
		var rect := _screen_rect(node)
		out.rect = _plain(rect)
		var screen := root.get_visible_rect()
		if rect.has_area() and not screen.grow(0.5).encloses(rect):
			out.off_screen = "partly" if screen.intersects(rect) else "fully"
	return out


func _screen_rect(control: Control) -> Rect2:
	return control.get_global_transform_with_canvas() * Rect2(Vector2.ZERO, control.size)


## What a player could click now, each with a target that `click` accepts.
func _controls() -> Array[Dictionary]:
	var out: Array[Dictionary] = []
	var texts := {}
	for control: Control in root.find_children("*", "Control", true, false):
		if not control.is_visible_in_tree():
			continue
		var text := str(control.get("text")) if "text" in control else ""
		# click prefers buttons, so only another button makes a label ambiguous.
		if control is BaseButton:
			texts[text] = texts.get(text, 0) + 1
		elif control.mouse_filter == Control.MOUSE_FILTER_IGNORE or not (
				control is LineEdit or control is TextEdit or control is Slider
				or control is ScrollBar or control is SpinBox
				or control is ItemList or control is Tree or control is TabBar
				or control.gui_input.has_connections()):
			continue
		var item := {
			"click": _path_of(control),
			"type": control.get_class(),
			"rect": _plain(_screen_rect(control)),
		}
		if not text.is_empty():
			item.text = text
		if control is BaseButton and control.disabled:
			item.disabled = true
		out.append(item)
	for item in out:
		if item.has("text") and texts.get(item.text, 0) == 1 and ClassDB.is_parent_class(item.type, "BaseButton"):
			item.click = "text:" + String(item.text)
	return out


func _detail(node: Node) -> Dictionary:
	var out := _brief(node, 0)
	var script: Script = node.get_script()
	var variables := {}
	var changed := {}
	for property in node.get_property_list():
		var name: String = property.name
		if property.usage & PROPERTY_USAGE_SCRIPT_VARIABLE:
			variables[name] = _plain(node.get(name))
		elif property.usage & PROPERTY_USAGE_STORAGE and name != "script":
			var value: Variant = node.get(name)
			var normal: Variant = ClassDB.class_get_property_default_value(node.get_class(), name)
			if typeof(value) != typeof(normal) or value != normal:
				changed[name] = _plain(value)
	out.variables = variables
	out.changed_properties = changed
	out.groups = node.get_groups().map(func(group: StringName) -> String: return String(group)).filter(
			func(group: String) -> bool: return not group.begins_with("_"))
	out.children = node.get_children().map(
			func(child: Node) -> String: return "%s (%s)" % [child.name, child.get_class()])
	var methods: Array[String] = []
	var signals: Array[String] = []
	if script != null:
		for method in script.get_script_method_list():
			if not String(method.name).begins_with("@"):
				_append_once(methods, _signature(method))
		for item in script.get_script_signal_list():
			_append_once(signals, _signature(item))
	out.methods = methods
	out.signals = signals
	var connections: Array[String] = []
	for item in node.get_signal_list():
		for link in node.get_signal_connection_list(item.name):
			var callable: Callable = link.callable
			var owner := callable.get_object()
			var whose := _path_of(owner) if owner is Node and owner.is_inside_tree() else "<%s>" % (
					owner.get_class() if owner != null else "lambda")
			# Native targets such as Viewport::canvas_parent_mark_dirty are engine wiring.
			if owner != self and not "::" in String(callable.get_method()):
				connections.append("%s -> %s.%s" % [item.name, whose, callable.get_method()])
	out.connections = connections
	return out


func _append_once(list: Array[String], item: String) -> void:
	if not item in list:
		list.append(item)


func _signature(method: Dictionary) -> String:
	var parts: Array = method.args.map(func(arg: Dictionary) -> String:
		var type: String = arg["class_name"] if arg["class_name"] != &"" else (
				"Variant" if arg.type == TYPE_NIL else type_string(arg.type))
		return "%s: %s" % [arg.name, type])
	return "%s(%s)" % [method.name, ", ".join(parts)]


func _finish(how: String) -> void:
	written = true
	for step in expects + waiting if how != "stopped_at_failure" else []:
		expect_results.append({"index": int(step.index), "ok": false, "tick": tick,
				"reason": "run ended before this was settled"})
	_write(how)


func _write(how: String) -> void:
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
		"inspect": inspection,
		"edit": edited,
		"shots": shots,
	}
	errors.lock.unlock()
	if recording:
		result.recorded = {"steps": _recorded_steps(), "skipped": skipped}
	# Written whole, then renamed, so a kill never leaves half a file.
	var path := OS.get_environment("GDPILOT_RESULT")
	var file := FileAccess.open(path + ".part", FileAccess.WRITE)
	file.store_string(JSON.stringify(result, "", false, true))
	file.close()
	DirAccess.rename_absolute(path + ".part", path)
