extends CharacterBody2D

var jumps := 0


func _physics_process(delta: float) -> void:
	velocity.y += 980.0 * delta
	if is_on_floor() and Input.is_action_just_pressed("jump"):
		velocity.y = -400.0
		jumps += 1
	velocity.x = 200.0 * Input.get_action_strength("right")
	move_and_slide()
