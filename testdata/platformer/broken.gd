extends Node2D


func _physics_process(_delta: float) -> void:
	if Engine.get_physics_frames() == 5:
		var nothing: Node = null
		nothing.queue_free()
