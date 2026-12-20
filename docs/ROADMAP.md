# Hoja de ruta — Code Flock (red de peers)

Desde la 0.5 Code Flock es una red de peers iguales sobre Tailscale, ssh, tmux y git, sin Controller ni daemon (ver [la spec de la red de peers](specs/p2p-peers.md)). Lo que dependía del Controller (scheduler, Projects, Tasks, Workflows, Environments, secretos centralizados, presupuestos, auditoría central) se descartó el 2026-11-25: sus specs están en [`specs/archive/`](specs/archive/) como `abandoned`. La [especificación técnica](codefabric-spec.md) describe el producto con Controller y se conserva como registro histórico.

## Siguiente

- **Cuota del plan de Claude Code** (los límites que muestra `/usage`), y lo mismo para Codex con el login de ChatGPT: #309. Primero un estudio: de dónde saca Claude Code ese dato y si cflk puede pedirlo sin mover el token. Hoy la cuota de Claude sale `unsupported` ([provider-openrouter-google-harness-quota](specs/provider-openrouter-google-harness-quota.md)).
- **Sin probar a mano:** `cflk models` con admin key y un login caducado en un peer al que se llega por ssh.
- **Restos menores** de la beta.2: `clean --force` de un Job de otro peer se niega y da el `ssh … cflk clean` del dueño; los `.start` huérfanos de antes del arreglo siguen en disco; los registros anteriores conservan el nombre del peer con mayúsculas.

## Después

- Adaptadores de OpenCode y Pi, con export y resume de la sesión para que `move` funcione ([opencode-pi-adapters](specs/opencode-pi-adapters.md)). No depende del Controller; a la spec le falta pedir el export y el resume.
- Entrada estructurada de Codex, solo si su `notify` no ve las preguntas ([codex-structured-input](specs/codex-structured-input.md)). La spec sigue escrita para el Controller y hay que reescribirla para la red de peers antes de implementarla.
- Uso y estado de OpenRouter y Google, que la 0.8 dejó fuera ([provider-openrouter-google-harness-quota](specs/provider-openrouter-google-harness-quota.md)).

## v0.8.0 — publicada (2026-12-19)

Lo que estaba repartido entre la 0.5 final, la 0.6, la 0.7 y la 0.8 salió junto en la `v0.8.0` (#272), con la fórmula de Homebrew `codeflock` (migra desde `codefabric`). La prueba en la flota, de la beta.1 a la beta.4, está en el [runbook](runbooks/release.md). La retirada del Controller y los fallos de la prueba de la 0.5 se cerraron en la 0.5.0-beta.3 y #242–#246.

**Mantener la flota**
- Versiones en la red: los peers hablan solo dentro de la misma minor, y uno de otra sale `outdated` ([peer-versions](specs/peer-versions.md), #248 #253).
- `cflk peers upgrade [peer|--all]` con la misma verificación de firma que `install.sh` ([binary-distribution-upgrade](specs/binary-distribution-upgrade.md), #249).
- Avisos por ntfy o un hook cuando un Job espera, termina o falla ([notifications-integrations](specs/notifications-integrations.md), #250).
- `cflk mcp serve --http` con token ([mcp-http](specs/mcp-http.md), #254, cierra #143).

**Experimentos sin Controller**
- Snapshot de un Job vivo, `cflk fork` (con o sin la conversación, a otro peer o harness) y `cflk diff` ([fork-compare](specs/fork-compare.md), #256 #257 #261).
- `cflk eval` sobre un snapshot, en un worktree aparte del peer dueño, y `pull --finish --eval` ([evaluators](specs/evaluators.md), #258 #260).
- `pull --finish --pr`/`--merge` con `gh` en el checkout del usuario ([promote](specs/promote.md), #255).

**Visibilidad**
- Tokens por Job ([usage-attribution](specs/usage-attribution.md), #262 #263), cuota por peer ([provider-openrouter-google-harness-quota](specs/provider-openrouter-google-harness-quota.md), #264), `cflk models` ([provider-anthropic-openai](specs/provider-anthropic-openai.md), #265 #267) y un panel de uso en el tui ([models-tui](specs/models-tui.md), #271).
- `cflk transcript` ([run-insights](specs/run-insights.md), #266 #268 #269) y `cflk stats` ([analytics-history](specs/analytics-history.md), #270).
