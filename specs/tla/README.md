# TLA+ models

| Model | Code | Configurations |
|---|---|---|
| `SendGate.tla` | `SendGate.swift`, `ScreenCaptureEncoder.swift` | `SendGate.cfg`: the client answers pings. `SendGateSilent.cfg`: it never does. |
| `Curtain.tla` | `CurtainManager.swift` | `Curtain.cfg` |

Check a model with [`tla2tools.jar`](https://github.com/tlaplus/tlaplus/releases) and Java 11 or later:

```bash
cd specs/tla
java -cp tla2tools.jar tlc2.TLC -config SendGate.cfg SendGate.tla
java -cp tla2tools.jar tlc2.TLC -config SendGateSilent.cfg SendGate.tla
java -cp tla2tools.jar tlc2.TLC -config Curtain.cfg Curtain.tla
```

When code and model differ, fix the code or extend the model. Do not weaken a property to make a model pass.
