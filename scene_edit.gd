# The project's warning settings apply here too, and may turn warnings into errors.
@warning_ignore_start("untyped_declaration", "inferred_declaration", "unsafe_property_access", "unsafe_method_access",
		"unsafe_cast", "unsafe_call_argument", "return_value_discarded", "integer_division")
extends RefCounted
## Reads and edits .tscn files through the engine. Loaded by runner.gd.
## Nothing here touches the project: results go to a file that Go puts in place.

const NONE := "<none>"  # never a var_to_str() result, where text is quoted

var errors: RefCounted  # runner.gd's ErrorLog
var plain: Callable
var warnings: Array[String] = []
var scene_root: Node
var playing := false  # sets values in a running game, where nothing is saved
var coded: Dictionary = {}  # "instance id:name" of values that script code assigns


func run(request: Dictionary) -> Dictionary:
	var packed: PackedScene
	if String(request.get("new", "")).is_empty():
		packed = load(request.path) as PackedScene
		if packed == null or not packed.can_instantiate():
			return {"error": "the scene does not load"}
		if request.ops.is_empty():
			return {"view": view(packed), "warnings": warnings}
		scene_root = packed.instantiate(PackedScene.GEN_EDIT_STATE_MAIN)
		if scene_root == null:
			return {"error": "the scene does not instantiate"}
		_note_coded_values(packed)
		var lost := _round_trip_losses(packed)
		if not lost.is_empty() and not request.force:
			return {"error": "saving this scene would change things you did not ask for (--force to accept): "
					+ "; ".join(lost.slice(0, 10))}
		for item in lost:
			warnings.append("changed by loading: " + item)
	else:
		var made: Variant = _create(request.new)
		if made is String:
			return {"error": made}
		scene_root = made
		scene_root.name = String(request.path).get_file().get_basename().to_pascal_case()

	for i in request.ops.size():
		var before: int = errors.items.size()
		var problem := _apply(request.ops[i])
		if not problem.is_empty():
			var logged: Array = errors.items.slice(before).map(func(e: Dictionary) -> String: return e.message)
			if not logged.is_empty():
				problem += " (" + "; ".join(logged) + ")"
			return {"error": problem, "op": i}

	var result := _pack()
	if result == null:
		return {"error": "the edited scene could not be packed"}
	if ResourceSaver.save(result, request.out) != OK:
		return {"error": "the edited scene could not be written"}
	var again := ResourceLoader.load(request.out, "PackedScene", ResourceLoader.CACHE_MODE_IGNORE) as PackedScene
	if again == null or _fingerprint(again) != _fingerprint(result):
		return {"error": "the edited scene did not survive being saved and loaded"}
	var uids := {}
	for path in ResourceLoader.get_dependencies(request.out):
		path = path.get_slice("::", 2) if "::" in path else path
		var id := ResourceLoader.get_resource_uid(path)
		if id != ResourceUID.INVALID_ID:
			uids[path] = ResourceUID.id_to_text(id)
	var out := {"view": view(result), "warnings": warnings, "uids": uids,
			"uid": ResourceUID.id_to_text(ResourceUID.create_id())}
	scene_root.free()
	return out


# --- reading ---------------------------------------------------------------

func view(packed: PackedScene) -> Dictionary:
	var state := packed.get_state()
	var nodes: Array[Dictionary] = []
	for i in state.get_node_count():
		var node := {"path": _state_path(state, i), "type": String(state.get_node_type(i))}
		var instance := state.get_node_instance(i)
		if instance != null:
			node.instance = instance.resource_path
		if not state.get_node_groups(i).is_empty():
			node.groups = Array(state.get_node_groups(i)).map(func(g: String) -> String: return g)
		var properties := {}
		for j in state.get_node_property_count(i):
			properties[String(state.get_node_property_name(i, j))] = describe(state.get_node_property_value(i, j))
		node.properties = properties
		nodes.append(node)
	return {"nodes": nodes, "connections": _connections(state)}


func _connections(state: SceneState) -> Array[String]:
	var out: Array[String] = []
	for i in state.get_connection_count():
		out.append("%s:%s -> %s:%s" % [_clean(state.get_connection_source(i)), state.get_connection_signal(i),
				_clean(state.get_connection_target(i)), state.get_connection_method(i)])
	return out


func _clean(path: NodePath) -> String:
	return String(path).trim_prefix("./")


func _state_path(state: SceneState, i: int) -> String:
	return _clean(state.get_node_path(i))


## Like the runner's plain(), but shows what a resource is in the form `set` takes.
func describe(value: Variant, depth := 0) -> Variant:
	if value is Resource:
		if not value.resource_path.is_empty() and not "::" in value.resource_path:
			return value.resource_path
		var out := {"new": value.get_class()}
		if depth < 4:
			for property in value.get_property_list():
				if not property.usage & PROPERTY_USAGE_STORAGE or property.name in [
						"script", "resource_local_to_scene", "resource_name", "resource_path", "resource_scene_unique_id"]:
					continue
				var held: Variant = value.get(property.name)
				if not _same(held, ClassDB.class_get_property_default_value(value.get_class(), property.name)):
					out[property.name] = describe(held, depth + 1)
		return out
	if value is Array:
		return value.map(func(item: Variant) -> Variant: return describe(item, depth + 1))
	if value is Dictionary:
		var out := {}
		for key: Variant in value:
			out[str(key)] = describe(value[key], depth + 1)
		return out
	return plain.call(value)


## Equality that cannot fail: == is an error between some types, such as an
## Array and a PackedStringArray.
func _same(a: Variant, b: Variant) -> bool:
	if typeof(a) == typeof(b):
		return a == b
	return a is Array and typeof(b) > TYPE_ARRAY and a == Array(b) or b is Array and typeof(a) > TYPE_ARRAY and Array(a) == b


# --- not losing anything ---------------------------------------------------

func _fingerprint(packed: PackedScene) -> Dictionary:
	var state := packed.get_state()
	var nodes := {}
	for i in state.get_node_count():
		var groups := Array(state.get_node_groups(i))
		groups.sort()
		var instance := state.get_node_instance(i)
		var properties := {}
		for j in state.get_node_property_count(i):
			properties[String(state.get_node_property_name(i, j))] = var_to_str(describe(state.get_node_property_value(i, j)))
		nodes[_state_path(state, i)] = {
			"type": String(state.get_node_type(i)),
			"instance": instance.resource_path if instance != null else "",
			"groups": groups,
			"properties": properties,
		}
	var links := _connections(state)
	links.sort()
	return {"nodes": nodes, "connections": links}


## Values that only exist because a script ran: assigned in _init, or given as a
## default Godot cannot evaluate, like PackedFloat32Array([1, 2]). The file does
## not mention them, and it should stay that way.
func _note_coded_values(packed: PackedScene) -> void:
	var again := PackedScene.new()
	if again.pack(scene_root) != OK:
		return
	var old: Dictionary = _fingerprint(packed).nodes
	var new: Dictionary = _fingerprint(again).nodes
	for path: String in new:
		var node := scene_root.get_node_or_null(path)
		if node == null or node.get_script() == null:
			continue
		var kept: Dictionary = old[path].properties if old.has(path) else {}
		for name: String in new[path].properties:
			if not kept.has(name) and _property(node, name).get("usage", 0) & PROPERTY_USAGE_SCRIPT_VARIABLE:
				coded[_key(node, name)] = true


func _key(node: Node, name: String) -> String:
	return "%d:%s" % [node.get_instance_id(), name]


## Packs the scene without the values noted above. PackedScene has no call for
## that, so this filters its node table: five header ints, then counted
## (name, value) pairs, then counted groups.
func _pack() -> PackedScene:
	var out := PackedScene.new()
	if out.pack(scene_root) != OK:
		return null
	if coded.is_empty():
		return out
	var bundle: Dictionary = out._bundled
	var table: PackedInt32Array = bundle.nodes
	var kept := PackedInt32Array()
	var at := 0
	for i in int(bundle.node_count):
		var node := scene_root.get_node(_state_path(out.get_state(), i))
		kept.append_array(table.slice(at, at + 5))
		var pairs := PackedInt32Array()
		for j in table[at + 5]:
			var pair := table.slice(at + 6 + j * 2, at + 8 + j * 2)
			if not coded.has(_key(node, bundle.names[pair[0] & 0x3FFFFFFF])):
				pairs.append_array(pair)
		at += 6 + table[at + 5] * 2
		kept.append(pairs.size() / 2)
		kept.append_array(pairs)
		kept.append_array(table.slice(at, at + 1 + table[at]))
		at += 1 + table[at]
	if at != table.size():
		return null
	bundle.nodes = kept
	out._bundled = bundle
	return out


## What an unedited load and save would change. Scripts run when a scene is
## instantiated outside the editor, so this cannot be assumed to be nothing.
func _round_trip_losses(packed: PackedScene) -> Array[String]:
	var out: Array[String] = []
	var again := _pack()
	if again == null:
		return ["the scene cannot be packed"]
	var old := _fingerprint(packed)
	var new := _fingerprint(again)
	for path: String in old.nodes:
		if not new.nodes.has(path):
			# An instanced child with nothing left to override needs no entry.
			if scene_root.get_node_or_null(path) == null:
				out.append("node %s disappears" % path)
			continue
		var a: Dictionary = old.nodes[path]
		var b: Dictionary = new.nodes[path]
		for key in ["type", "instance", "groups"]:
			# The type of an instanced node is implied, so files may omit it.
			if a[key] != b[key] and not (key == "type" and (a.type == "" or b.type == "")):
				out.append("%s: %s changes from %s to %s" % [path, key, a[key], b[key]])
		var node := scene_root.get_node(path)
		for name: String in a.properties:
			if b.properties.get(name, NONE) == a.properties[name]:
				continue
			if not name in node and not "/" in name:
				warnings.append("%s:%s no longer exists and is dropped, as the editor would" % [path, name])
			elif b.properties.has(name) or var_to_str(describe(node.get(name))) != a.properties[name]:
				out.append("%s:%s changes" % [path, name])
		for name: String in b.properties:
			if a.properties.has(name):
				continue
			# The engine derives some values from others, such as grow directions
			# from an anchor preset. A script variable could hold anything.
			if _property(node, name).get("usage", 0) & PROPERTY_USAGE_SCRIPT_VARIABLE:
				out.append("%s:%s is set by code" % [path, name])
			else:
				warnings.append("%s:%s was implied and is now saved" % [path, name])
	for path: String in new.nodes:
		if not old.nodes.has(path):
			out.append("node %s appears" % path)
	if old.connections != new.connections:
		out.append("signal connections change")
	return out


# --- editing ---------------------------------------------------------------

func _apply(op: Dictionary) -> String:
	if op.has("add"):
		return _add(op)
	if op.has("set"):
		var node := _find(op.set)
		return _missing(op.set) if node == null else _configure(node, op)
	if op.has("remove"):
		return _remove(op.remove)
	if op.has("rename"):
		return _rename(op.rename, op.to)
	if op.has("move"):
		return _move(op)
	if op.has("connect"):
		return _connect(op, true)
	return _connect(op, false)


func _find(path: String) -> Node:
	return scene_root.get_node_or_null(path)


func _missing(path: String) -> String:
	var all: Array[String] = []
	for node in scene_root.find_children("*", "", true, false):
		all.append(String(scene_root.get_path_to(node)))
	return "no node '%s' in the scene%s" % [path, _closest(path, all)]


func _closest(wanted: String, names: Array) -> String:
	var best := ""
	var score := 0.4
	for name: String in names:
		var s := wanted.to_lower().similarity(name.to_lower())
		if s > score:
			score = s
			best = name
	return "" if best.is_empty() else "; did you mean '%s'?" % best


## A node from an engine class or a project class_name, or an error message.
func _create(type: String) -> Variant:
	if ClassDB.class_exists(type):
		if not ClassDB.is_parent_class(type, "Node") or not ClassDB.can_instantiate(type):
			return "%s is not a node type that can be created" % type
		return ClassDB.instantiate(type)
	for item in ProjectSettings.get_global_class_list():
		if item["class"] == type:
			var script := load(item.path) as Script
			if script == null or not script.can_instantiate() or not ClassDB.is_parent_class(script.get_instance_base_type(), "Node"):
				return "%s is not a node type that can be created" % type
			var node: Node = ClassDB.instantiate(script.get_instance_base_type())
			node.set_script(script)
			return node
	return "unknown node type '%s'%s" % [type, _closest(type, Array(ClassDB.get_inheriters_from_class("Node")))]


func _add(op: Dictionary) -> String:
	var parent := _find(op.get("parent", "."))
	if parent == null:
		return _missing(op.parent)
	var bad := _bad_name(parent, op.add)
	if not bad.is_empty():
		return bad
	var node: Node
	if op.has("scene"):
		var packed := load(op.scene) as PackedScene if ResourceLoader.exists(op.scene) else null
		if packed == null:
			return "cannot load scene '%s'" % op.scene
		node = packed.instantiate(PackedScene.GEN_EDIT_STATE_INSTANCE)
	else:
		var made: Variant = _create(op.type)
		if made is String:
			return made
		node = made
	node.name = op.add
	parent.add_child(node)
	node.owner = scene_root
	_make_editable(parent)
	if op.has("index"):
		if op.index >= parent.get_child_count():
			return "index %d is past the last child" % op.index
		parent.move_child(node, op.index)
	return _configure(node, op)


func _bad_name(parent: Node, name: String) -> String:
	if name.is_empty() or name.validate_node_name() != name:
		return "'%s' is not a valid node name" % name
	if parent.has_node(name):
		return "%s already has a child named '%s'" % [scene_root.get_path_to(parent), name]
	return ""


## Changes inside an instanced scene are only saved if it has editable children.
func _make_editable(node: Node) -> void:
	if playing:
		return
	while node != scene_root and node != null:
		if node.owner != scene_root and node.owner != null:
			scene_root.set_editable_instance(node.owner, true)
			node = node.owner
		else:
			node = node.get_parent()


## For a running game: like a set step, and also checks values inside a property.
func set_values(node: Node, values: Dictionary) -> String:
	var problem := _configure(node, {"values": values})
	if not problem.is_empty():
		return problem
	for name: String in values:
		if ":" in name:
			var held: Variant = node.get_indexed(NodePath(name))
			if (values[name] is float or values[name] is int) and not (
					(held is float or held is int) and is_equal_approx(held, values[name])):
				return "%s does not accept %s; it is %s" % [name, JSON.stringify(values[name]), JSON.stringify(describe(held))]
	return ""


func _configure(node: Node, op: Dictionary) -> String:
	_make_editable(node)
	var values: Dictionary = op.get("values", {})
	# The script decides which other properties exist.
	if values.has("script"):
		var problem := _put(node, "script", values.script)
		if not problem.is_empty():
			return problem
	if values.has("anchors_preset"):
		var problem := _allow_preset(node)
		if not problem.is_empty():
			return problem
		problem = _put(node, "anchors_preset", values.anchors_preset)
		if not problem.is_empty():
			return problem
	for name: String in values:
		if not name in ["script", "anchors_preset"]:
			var problem := _put(node, name, values[name], false)
			if not problem.is_empty():
				return problem
	# One value can limit another, like max_value and value, so only the state
	# after all of them counts, with a second try for the ones that came early.
	for name: String in values:
		if name != "script" and not ":" in name and not _holds(node, name, values[name]):
			var problem := _put(node, name, values[name])
			if not problem.is_empty():
				return problem
	for name: String in values:
		name = name.get_slice(":", 0)
		if coded.erase(_key(node, name)) and _same(node.get(name), node.get_script().get_property_default_value(name)):
			return "%s cannot be saved as its default, because the script replaces it when it starts" % name
	if op.has("groups"):
		for group in node.get_groups():
			if not String(group).begins_with("_"):
				node.remove_from_group(group)
		for group: String in op.groups:
			node.add_to_group(group, true)
	return ""


func _remove(path: String) -> String:
	var node := _find(path)
	if node == null:
		return _missing(path)
	if node == scene_root:
		return "the root node cannot be removed"
	if node.owner != scene_root:
		return "'%s' belongs to an instanced scene; edit that scene, or hide the node here" % path
	var links := _node_links()
	node.get_parent().remove_child(node)
	for link in links:
		if link.target == node or node.is_ancestor_of(link.target):
			if link.node != node and not node.is_ancestor_of(link.node):
				warnings.append("%s:%s still points to removed '%s'" % [scene_root.get_path_to(link.node), link.name, path])
	node.free()
	return ""


func _rename(path: String, to: String) -> String:
	var node := _find(path)
	if node == null:
		return _missing(path)
	if node != scene_root and node.owner != scene_root:
		return "'%s' belongs to an instanced scene and cannot be renamed here" % path
	if String(node.name) == to:
		return ""
	var bad := _bad_name(node.get_parent(), to) if node != scene_root else (
			"" if to.validate_node_name() == to else "'%s' is not a valid node name" % to)
	if not bad.is_empty():
		return bad
	var links := _node_links()
	var tracks := _broken_tracks()
	node.name = to
	_repair(links, tracks)
	return ""


func _move(op: Dictionary) -> String:
	var node := _find(op.move)
	if node == null:
		return _missing(op.move)
	if node == scene_root or node.owner != scene_root:
		return "'%s' cannot be moved here" % op.move
	var parent := node.get_parent()
	if op.has("parent"):
		parent = _find(op.parent)
		if parent == null:
			return _missing(op.parent)
	if parent == node or node.is_ancestor_of(parent):
		return "'%s' cannot be moved inside itself" % op.move
	if parent != node.get_parent():
		var bad := _bad_name(parent, node.name)
		if not bad.is_empty():
			return bad
		var links := _node_links()
		var tracks := _broken_tracks()
		var owned := node.find_children("*", "", true, false).filter(
				func(child: Node) -> bool: return child.owner == scene_root)
		# Leaving the tree clears owners, and unowned nodes are not saved.
		node.owner = null
		for child: Node in owned:
			child.owner = null
		node.get_parent().remove_child(node)
		parent.add_child(node)
		node.owner = scene_root
		for child: Node in owned:
			child.owner = scene_root
		_make_editable(parent)
		_repair(links, tracks)
	if op.has("index"):
		if op.index >= parent.get_child_count():
			return "index %d is past the last child" % op.index
		parent.move_child(node, op.index)
	return ""


## Every NodePath property that currently leads somewhere.
func _node_links() -> Array[Dictionary]:
	var out: Array[Dictionary] = []
	for node: Node in [scene_root] + scene_root.find_children("*", "", true, false):
		for property in node.get_property_list():
			if property.type != TYPE_NODE_PATH or not property.usage & PROPERTY_USAGE_STORAGE:
				continue
			var path: NodePath = node.get(property.name)
			var target := node.get_node_or_null(path) if not path.is_empty() else null
			if target != null:
				out.append({"node": node, "name": property.name, "target": target, "sub": path.get_concatenated_subnames()})
	return out


func _repair(links: Array[Dictionary], known_broken: Array[String]) -> void:
	for link in links:
		var node: Node = link.node
		var path := String(node.get_path_to(link.target))
		if not String(link.sub).is_empty():
			path += ":" + String(link.sub)
		if node.get(link.name) != NodePath(path) and node.get_node_or_null(node.get(link.name)) != link.target:
			node.set(link.name, NodePath(path))
	for track in _broken_tracks():
		if not track in known_broken:
			warnings.append("animation track no longer finds its node: " + track)


func _broken_tracks() -> Array[String]:
	var out: Array[String] = []
	for player: AnimationPlayer in scene_root.find_children("*", "AnimationPlayer", true, false):
		var base := player.get_node_or_null(player.root_node)
		for name in player.get_animation_list():
			var animation := player.get_animation(name)
			for i in animation.get_track_count():
				var path := animation.track_get_path(i)
				if base == null or base.get_node_or_null(NodePath(path.get_concatenated_names())) == null:
					out.append("%s/%s" % [name, path])
	return out


func _connect(op: Dictionary, on: bool) -> String:
	var spec: String = op.connect if on else op.disconnect
	var split := spec.rfind(":")
	var source := _find(spec.left(split))
	var name := spec.substr(split + 1)
	if source == null:
		return _missing(spec.left(split))
	var target := _find(op.to)
	if target == null:
		return _missing(op.to)
	if not source.has_signal(name):
		return "%s has no signal '%s'%s" % [source.get_class(), name,
				_closest(name, source.get_signal_list().map(func(s: Dictionary) -> String: return s.name))]
	if not target.has_method(op.method):
		return "'%s' has no method '%s'; write it in the script first" % [op.to, op.method]
	var callable := Callable(target, op.method)
	if source.is_connected(name, callable) == on:
		return "%s is %s connected to %s.%s" % [spec, "already" if on else "not", op.to, op.method]
	if on:
		source.connect(name, callable, CONNECT_PERSIST)
	else:
		source.disconnect(name, callable)
	return ""


# --- values ----------------------------------------------------------------

func _property(object: Object, name: String) -> Dictionary:
	for property in object.get_property_list():
		if property.name == name and not property.usage & (PROPERTY_USAGE_CATEGORY | PROPERTY_USAGE_GROUP | PROPERTY_USAGE_SUBGROUP):
			return property
	return {}


## Presets are ignored unless the layout mode allows them, which the editor
## arranges on its own.
func _allow_preset(node: Node) -> String:
	if not node is Control:
		return ""
	var parent := node.get_parent()
	if parent is Container:
		return "anchors_preset has no effect here: the parent %s is a %s, which places its children; use size_flags_horizontal and size_flags_vertical" % [
				parent.name, parent.get_class()]
	node.set("layout_mode", 1 if parent is Control else 3)
	return ""


func _holds(object: Object, name: String, value: Variant) -> bool:
	var property := _property(object, name)
	if property.is_empty():
		return true
	var converted := _convert(value, property, object)
	return converted.has("error") or _close(object.get(name), converted.value)


func _close(held: Variant, wanted: Variant) -> bool:
	if typeof(held) == typeof(wanted) and typeof(held) in [TYPE_FLOAT, TYPE_VECTOR2, TYPE_VECTOR3, TYPE_COLOR, TYPE_RECT2]:
		return is_equal_approx(held, wanted) if held is float else held.is_equal_approx(wanted)
	return var_to_str(describe(held)) == var_to_str(describe(wanted))


func _put(object: Object, name: String, value: Variant, verify := true) -> String:
	if name == "name" and object is Node:
		return "use a rename step to change a node's name"
	var parts := name.split(":", true, 1)
	var property := _property(object, parts[0])
	if property.is_empty():
		if name.begins_with("metadata/"):
			object.set_meta(name.trim_prefix("metadata/"), _untyped(value))
			return ""
		return "%s has no property '%s'%s" % [_type_name(object), parts[0],
				_closest(parts[0], object.get_property_list().map(func(p: Dictionary) -> String: return p.name))]
	if property.usage & PROPERTY_USAGE_READ_ONLY:
		return "%s is read-only" % name
	if parts.size() == 2:
		var held: Variant = object.get(parts[0])
		if held is Resource:
			if not playing and not held.resource_path.is_empty() and not "::" in held.resource_path:
				return "%s is the shared file %s; edit that instead" % [parts[0], held.resource_path]
			return _put(held, parts[1], value)
		var current: Variant = object.get_indexed(NodePath(name))
		if not (current is float or current is int) or not (value is float or value is int):
			return "cannot set %s to %s" % [name, JSON.stringify(value)]
		object.set_indexed(NodePath(name), value)
		return ""
	var converted := _convert(value, property, object)
	if converted.has("error"):
		return "%s: %s" % [name, converted.error]
	object.set(name, converted.value)
	if verify and not _close(object.get(name), converted.value):
		return "%s does not accept %s here; it stays at %s, because of another property or the node's own code" % [
				name, JSON.stringify(value), JSON.stringify(describe(object.get(name)))]
	return ""


func _type_name(object: Object) -> String:
	var script: Script = object.get_script()
	return "%s (%s)" % [object.get_class(), script.resource_path] if script != null else object.get_class()


func _fail(value: Variant, wanted: String) -> Dictionary:
	return {"error": "expected %s, got %s" % [wanted, JSON.stringify(value)]}


## JSON has only floats; whole numbers in untyped places were meant as ints.
func _untyped(value: Variant) -> Variant:
	if value is float and value == floorf(value):
		return int(value)
	if value is Array:
		return value.map(_untyped)
	if value is Dictionary:
		var out := {}
		for key: Variant in value:
			out[key] = _untyped(value[key])
		return out
	return value


func _convert(value: Variant, property: Dictionary, object: Object) -> Dictionary:
	var type: int = property.type
	if value is Dictionary and value.size() == 1 and value.has("var"):
		var parsed: Variant = str_to_var(str(value.var))
		if type != TYPE_NIL and typeof(parsed) != type:
			return _fail(value, "a %s" % type_string(type))
		return {"value": parsed}
	match type:
		TYPE_NIL:
			return {"value": _untyped(value)}
		TYPE_BOOL:
			return {"value": value} if value is bool else _fail(value, "true or false")
		TYPE_INT:
			if value is String:
				return _enum(value, property, object)
			return {"value": int(value)} if value is float and value == floorf(value) else _fail(value, "a whole number")
		TYPE_FLOAT:
			return {"value": value} if value is float else _fail(value, "a number")
		TYPE_STRING, TYPE_STRING_NAME, TYPE_NODE_PATH:
			return {"value": type_convert(value, type)} if value is String else _fail(value, "text")
		TYPE_COLOR:
			if value is String:
				var a := Color.from_string(value, Color(0, 0, 0, 0))
				return {"value": a} if a == Color.from_string(value, Color(1, 1, 1, 1)) else _fail(value, "a color")
			if _is_numbers(value, 3):
				return {"value": Color(value[0], value[1], value[2])}
			return {"value": Color(value[0], value[1], value[2], value[3])} if _is_numbers(value, 4) else _fail(value, "a color")
		TYPE_VECTOR2, TYPE_VECTOR2I:
			return {"value": type_convert(Vector2(value[0], value[1]), type)} if _is_numbers(value, 2) else _fail(value, "[x, y]")
		TYPE_VECTOR3, TYPE_VECTOR3I:
			return {"value": type_convert(Vector3(value[0], value[1], value[2]), type)} if _is_numbers(value, 3) else _fail(value, "[x, y, z]")
		TYPE_RECT2, TYPE_RECT2I:
			return {"value": type_convert(Rect2(value[0], value[1], value[2], value[3]), type)} if _is_numbers(value, 4) else _fail(value, "[x, y, width, height]")
		TYPE_OBJECT:
			return _object(value, property, object)
		TYPE_DICTIONARY:
			return {"value": _untyped(value)} if value is Dictionary else _fail(value, "an object")
		TYPE_ARRAY:
			return _array(value, property, object)
	if type >= TYPE_PACKED_BYTE_ARRAY and value is Array:
		var item := {"type": {
			TYPE_PACKED_BYTE_ARRAY: TYPE_INT, TYPE_PACKED_INT32_ARRAY: TYPE_INT, TYPE_PACKED_INT64_ARRAY: TYPE_INT,
			TYPE_PACKED_FLOAT32_ARRAY: TYPE_FLOAT, TYPE_PACKED_FLOAT64_ARRAY: TYPE_FLOAT,
			TYPE_PACKED_STRING_ARRAY: TYPE_STRING, TYPE_PACKED_VECTOR2_ARRAY: TYPE_VECTOR2,
			TYPE_PACKED_VECTOR3_ARRAY: TYPE_VECTOR3, TYPE_PACKED_COLOR_ARRAY: TYPE_COLOR,
		}.get(type, TYPE_NIL), "hint": 0, "hint_string": ""}
		var items := _each(value, item, object)
		return items if items.has("error") else {"value": type_convert(items.value, type)}
	return {"error": "a %s is written as {\"var\": \"%s(...)\"}" % [type_string(type), type_string(type)]}


func _is_numbers(value: Variant, count: int) -> bool:
	return value is Array and value.size() == count and value.all(func(n: Variant) -> bool: return n is float)


## Accepts a constant as `gdpilot api` shows it, or the editor's label for it.
func _enum(value: String, property: Dictionary, object: Object) -> Dictionary:
	var type := object.get_class()
	var wanted := _enum_of(property, object)
	if ClassDB.class_has_integer_constant(type, value) and "." in wanted and (
			ClassDB.class_get_integer_constant_enum(type, value) == StringName(wanted.get_slice(".", 1))):
		return {"value": ClassDB.class_get_integer_constant(type, value)}
	if property.hint != PROPERTY_HINT_ENUM:
		return _fail(value, "a whole number or a constant of %s" % type)
	var next := 0
	var names: Array[String] = []
	var best := ""
	var found := 0
	var given := _bare(value)
	# A global constant such as HORIZONTAL_ALIGNMENT_CENTER is unknown to ClassDB,
	# so it is matched by its enum's name in front and the label at the end.
	var constant := value == value.to_upper() and "_" in value and not "." in wanted and given.begins_with(_bare(wanted))
	for entry: String in String(property.hint_string).split(","):
		var pair := entry.split(":")
		if pair.size() > 1:
			next = int(pair[1])
		var label := _bare(pair[0])
		if pair[0].to_lower() == value.to_lower() or label == given:
			return {"value": next}
		if constant and given.ends_with(label) and label.length() > best.length():
			best = label
			found = next
		names.append(pair[0])
		next += 1
	if not best.is_empty():
		return {"value": found}
	return {"error": "'%s' is not one of %s" % [value, ", ".join(names)]}


## The enum a property holds, like "Control.MouseFilter", or "" if not known.
func _enum_of(property: Dictionary, object: Object) -> String:
	if not String(property.get("class_name", "")).is_empty():
		return property["class_name"]
	if not property.has("name"):
		return ""
	var getter := ClassDB.class_get_property_getter(object.get_class(), property.name)
	for method in ClassDB.class_get_method_list(object.get_class()):
		if method.name == getter:
			return method["return"]["class_name"]
	return ""


func _bare(label: String) -> String:
	return label.get_slice("(", 0).to_lower().replace(" ", "").replace("_", "").replace("-", "")


func _each(values: Array, item: Dictionary, object: Object) -> Dictionary:
	var out := []
	for value: Variant in values:
		var converted := _convert(value, item, object)
		if converted.has("error"):
			return converted
		out.append(converted.value)
	return {"value": out}


func _array(value: Variant, property: Dictionary, object: Object) -> Dictionary:
	if not value is Array:
		return _fail(value, "a list")
	var current: Variant = object.get(property.name) if property.has("name") else null
	if not (current is Array and current.is_typed()):
		return {"value": _untyped(value)}
	var script: Script = current.get_typed_script()
	var type_name := String(current.get_typed_class_name())
	var items := _each(value, {"type": current.get_typed_builtin(), "hint": 0, "hint_string": "",
			"class_name": type_name}, object)
	if items.has("error"):
		return items
	return {"value": Array(items.value, current.get_typed_builtin(), type_name, script)}


func _object(value: Variant, property: Dictionary, object: Object) -> Dictionary:
	if value == null:
		return {"value": null}
	var wanted: String = property.hint_string if property.hint in [PROPERTY_HINT_RESOURCE_TYPE, PROPERTY_HINT_NODE_TYPE] else String(property.get("class_name", ""))
	var is_node: bool = property.hint == PROPERTY_HINT_NODE_TYPE or ClassDB.is_parent_class(wanted, "Node")
	var made: Object
	if value is String and is_node:
		made = _find(value)
		if made == null:
			return {"error": _missing(value)}
	elif value is String:
		if not ResourceLoader.exists(value):
			return {"error": "no resource at '%s'" % value}
		made = load(value)
	elif value is Dictionary and value.has("new"):
		if not ClassDB.is_parent_class(value.new, "Resource") or not ClassDB.can_instantiate(value.new):
			return {"error": "'%s' is not a resource type that can be created" % value.new}
		made = ClassDB.instantiate(value.new)
		for name: String in value:
			if name != "new":
				var problem := _put(made, name, value[name])
				if not problem.is_empty():
					return {"error": problem}
	else:
		return _fail(value, "a res:// path or {\"new\": \"Type\", ...}")
	if made == null:
		return {"error": "'%s' does not load" % value}
	if made is Script and not made.can_instantiate():
		return {"error": "the script has errors or is abstract"}
	if made is Script and object is Node and not ClassDB.is_parent_class(object.get_class(), made.get_instance_base_type()):
		return {"error": "%s extends %s, but the node is a %s" % [value, made.get_instance_base_type(), object.get_class()]}
	if not wanted.is_empty() and not Array(wanted.split(",")).any(func(name: String) -> bool:
			return made.is_class(name) or _has_script_class(made, name)):
		return {"error": "expected a %s, got a %s" % [wanted, made.get_class()]}
	return {"value": made}


func _has_script_class(object: Object, name: String) -> bool:
	var script: Script = object.get_script()
	while script != null:
		if script.get_global_name() == name:
			return true
		script = script.get_base_script()
	return false
