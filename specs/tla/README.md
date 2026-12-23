# TLA+ models

| Model | Code | Configurations |
|---|---|---|
| `SendGate.tla` | `SendGate.swift`, `ScreenCaptureEncoder.swift` | `SendGate.cfg`: the client answers pings. `SendGateSilent.cfg`: it never does. |
| `Curtain.tla` | `CurtainManager.swift`, `CurtainGuard.swift` | `Curtain.cfg` |
| `EncoderRecovery.tla` | `EncoderRecovery.swift`, `ScreenCaptureEncoder.swift` | `EncoderRecovery.cfg` |
| `MediaPath.tla` | `MediaPath.swift`, `companion/media.go` | `MediaPath.cfg` |

Check a model with [`tla2tools.jar`](https://github.com/tlaplus/tlaplus/releases) and Java 11 or later:

```bash
cd specs/tla
java -cp tla2tools.jar tlc2.TLC -config SendGate.cfg SendGate.tla
java -cp tla2tools.jar tlc2.TLC -config SendGateSilent.cfg SendGate.tla
java -cp tla2tools.jar tlc2.TLC -config Curtain.cfg Curtain.tla
java -cp tla2tools.jar tlc2.TLC -config MediaPath.cfg MediaPath.tla
java -cp tla2tools.jar tlc2.TLC -config EncoderRecovery.cfg EncoderRecovery.tla
```

When code and model differ, fix the code or extend the model. Do not weaken a property to make a model pass.
