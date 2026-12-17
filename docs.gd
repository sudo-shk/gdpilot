extends SceneTree
## Converts the editor's documentation cache to JSON for `gdpilot api`.


func _init() -> void:
	var cache := load(OS.get_environment("GDPILOT_DOCS")) as Resource
	var file := FileAccess.open(OS.get_environment("GDPILOT_RESULT"), FileAccess.WRITE)
	file.store_string(JSON.stringify(cache.get_meta("classes")))
	file.close()
	quit()
