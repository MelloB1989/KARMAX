# Building fleet/expo-chat on GitHub

The workflow `expo-chat` (`.github/workflows/expo-chat.yml`, scripts in `ci/`)
compiles `example/` and keeps pictures of it. You need no Xcode and no Android SDK.

## Pictures on GitHub

**Start it.** Push a branch named `fleet/<agent>/expo-chat*` that changes
something under `fleet/expo-chat/`. A name ending in `-ios` builds only iOS,
`-android` only Android, any other both. The branch must contain the workflow and
`ci/`: if it does not, merge `origin/ci/expo-chat` into it. Nothing is built
while `example/package.json` is missing.

A newer push to the same branch cancels the running build, both platforms.

**Fetch them.**

```sh
branch=$(git branch --show-current)
run=$(gh run list -R MelloB1989/karmax -w expo-chat.yml -b "$branch" -L1 --json databaseId --jq '.[0].databaseId')
gh run watch -R MelloB1989/karmax "$run"
gh run download -R MelloB1989/karmax "$run" -D "$(mktemp -d)/pics"
```

`gh run view -R MelloB1989/karmax "$run" --log-failed` shows why a build failed;
compile errors are also repeated by the last step, `Errors`.

| Artifact | Holds |
| --- | --- |
| `expo-chat-ios` | `shots/`, `script.mp4`, `filmstrip.png`, `xcodebuild.log`, crash reports |
| `expo-chat-android` | the same, with `gradle-x86_64.log`, `logcat.txt` and the APK |
| `expo-chat-android-armv7-apk` | `example-armeabi-v7a.apk` |

Pictures: `<scene>-<light|dark>.png` for each scene, `stream-<look>-mid.png`
three seconds into the stream, and `large-<scene>.png` (`all`, `question`,
`card`) at a large text size.

**What the example must do.**

- Start its script by itself, with no touch.
- Have `"scheme": "expochat"` and `"userInterfaceStyle": "automatic"` in its app
  config (Android also needs `expo-system-ui` for the latter).
- Take `expochat://play?scene=<all|stream|question|card|long>&look=<light|dark>`,
  both as the URL it was started with and while running. Without one it plays
  `scene=all` in the system's look.
- Stand still 8 seconds after launch in every scene, and play `all` within 25
  seconds. Other times go in `example/ci.json`: `{"settle": 12, "video": 40}`.
- Use npm (`package-lock.json` is used when present). Only `example/` is
  installed: what the module's JavaScript needs must be a dependency of the
  example, and the module is resolved from `../src`, without a build step.
