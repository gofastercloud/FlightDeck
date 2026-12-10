Output "/var/folders/5k/gdq0k2916ld83dy762zbg6700000gn/T/product-demo-21i57uqu/acorns-demo.raw.mp4"
Set Shell "bash"
Set Width 1280
Set Height 720
Set Framerate 30
Set FontSize 16
Set Padding 20
Set WindowBar Colorful
Set Theme "Catppuccin Mocha"
Set TypingSpeed 22ms
Env HOME "/tmp/bsq-demo-home"
Env PATH "/tmp/bsq-demo-bin:/opt/homebrew/bin:/usr/bin:/bin"
Env PS1 "$ "

Hide
Type "cd /tmp/bordersquirrel-demo"
Enter
Show

Hide
Type@22ms "export PS1='$ ' && clear"
Enter
Sleep 300ms
Show
Type@22ms "bsq acorn list"
Enter
Sleep 1400ms
Type@22ms "bsq acorn show threat-model"
Enter
Sleep 1800ms
Ctrl+L
Sleep 250ms
Type@22ms "bsq acorn show press"
Enter
Sleep 1300ms
Type@22ms "bsq acorn show studio"
Enter
Sleep 1500ms
Ctrl+L
Sleep 250ms
Type@22ms "bsq doctor --acorn threat-model"
Enter
Sleep 1600ms
Ctrl+L
Sleep 250ms
Type@22ms "bsq acorn check threat-model ."
Enter
Sleep 1400ms
Hide
Type@22ms "sed -i '' 's/auth.go:99/auth.go:3/' security/threat-model.md && clear"
Enter
Sleep 200ms
Show
Type@22ms "bsq acorn check threat-model . && echo '✓ Layer-1 gate passed'"
Enter
Sleep 1300ms
Type@22ms "bsq up --acorn threat-model --help 2>&1 | grep -A1 -E '^  -(acorn|grant|runtime)'"
Enter
Sleep 1800ms
