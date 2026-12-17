# Records demo/demo.gif. Run from the repository root, with gdpilot and godot on PATH:
#   vhs demo/demo.tape
Output demo/demo.gif

Require gdpilot
Require godot

Set Shell bash
Set FontFamily "JetBrainsMono Nerd Font, JetBrains Mono, monospace"
Set FontSize 17
Set Width 1080
Set Height 640
Set Padding 24
Set Theme "GitHub Dark"
Set TypingSpeed 45ms
Set Framerate 20

Hide
Type `game=$(mktemp -d) && demo/setup.sh "$game" && cd "$game" && clear` Enter
Sleep 4s
Show

Type "# Does everything load?" Enter
Type "gdpilot check" Enter
Sleep 3.5s

Type "sed -i 's/slid()/slide()/' player.gd" Enter
Type "gdpilot check" Enter
Sleep 2.5s

Type "# It loads. But does it play?" Enter
Type "gdpilot play tests/jump.json" Enter
Sleep 5s

Type "# The jump is too weak: it rises 5 pixels." Enter
Type "sed -i 's/-100/-400/' player.gd" Enter
Type "gdpilot swarm tests --seeds 1..50" Enter
Sleep 6s
