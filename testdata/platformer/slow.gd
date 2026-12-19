extends Node2D
## Each tick takes 50 ms of wall time, like a game busy compiling shaders.

var ticks := 0


func _physics_process(_delta: float) -> void:
	ticks += 1
	OS.delay_msec(50)
