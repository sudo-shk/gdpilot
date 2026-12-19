extends Node2D
## Small game covering what gdpilot must handle: physics, RNG, UI, saves.


class Model extends RefCounted:
	var stamp := 0


var score := 0
var clicks := 0
var keys := 0
var saves := 0
var wall_clock := 0
var model := Model.new()
var profile := {"level": 2, "tags": [1, 2]}
@export var drift := false


func _ready() -> void:
	$Coin.position.x = randf_range(150.0, 350.0)
	$Coin.body_entered.connect(func(body: Node2D) -> void:
		if body is CharacterBody2D:
			score += 1)
	$Button.pressed.connect(func() -> void: clicks += 1)
	# Counts launches through user://, so a shared directory would show up as 2+.
	if FileAccess.file_exists("user://save"):
		saves = int(FileAccess.get_file_as_string("user://save"))
	saves += 1
	FileAccess.open("user://save", FileAccess.WRITE).store_string(str(saves))
	if drift:
		wall_clock = Time.get_ticks_usec()
		model.stamp = wall_clock


func _unhandled_key_input(event: InputEvent) -> void:
	if event.is_pressed() and event.keycode == KEY_K:
		keys += 1


