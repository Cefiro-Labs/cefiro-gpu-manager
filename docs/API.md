# HTTP API

Everything is JSON over the same port as the UI. All routes but `POST /api/login`, `GET /api/session`,
`GET /d/{code}` and the static files need the session cookie. `/metrics` also takes `Authorization: Bearer <token>`.

Use the original `Host` header when proxying requests. Additional names go in `CEFIRO_GPU_MANAGER_HOSTS`.
Unknown hostnames return HTTP 421 before routing.

Types: `internal/model/model.go` and `internal/plan/plan.go`, mirrored in `web/src/lib/types.ts`.

Every request that is not a GET also needs the header `X-Cefiro-GPU-Manager-Token`, with the value that `POST /api/login` returned: a
cookie alone also reaches other web services on the same address. Without it the answer is 401. `POST /api/login` and
`POST /api/logout` do not need it, nor does the demo. The token belongs to that session and is not given again: a
browser that has lost it has to log in once more.

Errors: a 4xx/5xx status with `{"error": {"es": "...", "en": "..."}}`.

| Route | Body → answer |
|---|---|
| `GET /api/session` | → `{authenticated, generated, readOnly, simulated, version, apiToken}`; only the first when logged out |
| `POST /api/login` | `{password}` → `{token}`, or 401, or 429 with `retryAfter` (s) |
| `POST /api/logout` | → 204; the cookie is enough |
| `POST /api/password` | `{current, next}` → 204, and every session ends |
| `GET /api/state` | → `State`. `nextVfs` of a card is there when Cefiro has written an FWDATA with more partitions, which come with the restart |
| `GET /api/events` | Server-sent events: `state` (no data: read it again), `sample` (`Sample`; `hot` when the GPU is above `alertTempC`; without figures when `mode` is `asleep`, `off` or `silent`: a silent card does not answer, or its firmware is being written, and its `hot` is that of the last reading), `job` (`Job`, whole; `auto` when nobody asked for it), `downloads` (no data: something in `GET /api/downloads` has changed) |
| `GET /api/gpus/{bdf}/history?minutes=15` | → `History`. A point of `series` may be the average of several readings; `now` has the latest reading of each series whatever the period, or null when the card is not being measured (it sleeps, it does not answer, or something else has it). A card at rest is read once a minute on purpose, and its last reading stands until the next one |
| `GET /api/gpus/{bdf}/logs?boot=0&rev=…` | → `Logs`: what the system has written about the card, oldest first. `boot` counts back from the current one (`-1`, `-2`…), as in `boots`. With the `rev` of the last answer it only sends `{rev, same: true}` when there is nothing new. `level` is what a line means for the person, not its priority in the journal; `means` explains the known ones by `LogLine.means`. `unsure` marks a line that does not say which device or VM it is about. At most 1500 lines are sent, and `cut` counts those left out, but `found` (what is worth a look, the worst first), `unknown` (different messages written as warnings or errors that nobody has explained) and `failed` (changes by Cefiro that went wrong) come from all of them. In `found`, `unwritten` is how many more of that kind the kernel says that it left out of its log. `whole` is false when some lines are no longer kept or could not be read, and `more` is true while the end is still to be read: ask again to go on. `over` is true once all of an earlier start has been read: it will not change. `unlisted` is true while `boots` is empty because the list could not be read. A source that cannot be read carries its `reason`, and is tried again on the next request |
| `GET /api/gpus/{bdf}/logs/file?boot=0` | → the same lines as text, without what identifies the person or the machine, nor the names of guests that are gone, nor of the programs that were using the card. It begins with what is missing, if anything is |
| `GET /api/gpus/{bdf}/firmware?refresh=1` | → `FirmwareState`. `presets` are the ready-made choices of the four parts: `newest`, `stable` (published at least 90 days ago) and, where one is known, `flexible` (the FWDATA with the most partitions). Those that come to the same are one, with the others in `also`; there are none in rescue mode. At most one is `recommended`, and none if it would take partitions away. A part that cannot be written says so in `status`, also before its image is downloaded, and `loss` says in one sentence what writing it takes away. When the card has an FWDATA with the number of the golden, the part has another one in `via`, to be written first: write that image, restart, and ask again. `sources` brings both. `changes` has the same row by row for the FWDATA only, also while it is locked. `rare` is true when the public updates would leave the card with fewer partitions. `noReturn` is true when somebody else wrote an FWDATA with a higher anti-rollback number: the card does not take back the one it had. `imageFirst` is true when the image of the previous FWDATA should be in the library before restarting: the one that waits may take partitions away, and nothing can be written over it until then. `hasBackup` only counts copies taken from this card. `boardNote` says what is particular to that board, and `label` is the note that its maker left in the card, only to be shown. `writing` is true while somebody writes the card's firmware, Cefiro or not, and until the card answers again. If it is not a job, no event tells when it ends: ask again |
| `POST /api/gpus/{bdf}/firmware/protect` | `{protected: boolean} (required, non-null)` → 204; a successful FWDATA write protects it again |
| `GET /api/gpus/{bdf}/tuning` | → `TuningState`. `guide` has the goals to choose from and what each control needs on this machine; `more` of a need is only background. `powerCap.value` is the limit that the person set: while `hold` lowers it, the one in force is `power.cap` in `Sample`. `hold.failing` tells that the card does not take the limits |
| `GET /api/gpus/{bdf}/presets` | → `Preset[]` (`{id, title, body, note, config: SRIOVConfig}`): splits that this card admits. `note` is what to know before choosing one, and may be empty. `expected`, when there is one, is what the VMs of this machine ask for |
| `GET /api/guests` | → `{kind, name}[]`, the VMs and containers defined on the host |
| `GET /api/gpus/{bdf}/backups` | → `string[]`, file names, newest first. Those of a card that was in that slot before are there too: the name ends with the model |
| `GET /api/gpus/{bdf}/backups/{name}` | → zip |
| `GET /api/firmware/images` | → `Image[]` |
| `POST /api/firmware/images?name=x.bin` | raw body → `Image[]` added |
| `DELETE /api/firmware/images/{sha256}` | → 204 |
| `GET /api/firmware/sources` | → `Source[]`. `late`: it came out after this version of Cefiro, which checked who signed it. `odd` counts the images it has that this version does not understand |
| `GET /api/downloads` | → `Downloads`: `mode` (`auto`, `notify` or `off`), how the last `looks` at each publisher went (`status` is `ok`, `unreachable`, `refused`, `failed`, or empty before the first one; only with `ok` does an empty `found` mean that there is nothing new), what is `missing` for the cards and VMs of this machine (`status` is `next`, `running` with its `job`, `waiting`, `failed`, `stopped` or `ask`; `say` tells why), the Windows `drivers` for the `vms`, and what the `system` itself brings, which Cefiro does not download |
| `DELETE /api/downloads/drivers/{id}` | → 204; it does not come back by itself |
| `POST`, `DELETE /api/downloads/drivers/{id}/link` | makes a link to the driver, good for 24 hours, or takes it back → 204 |
| `GET /d/{code}`, `GET /d/{code}/{file}` | → the driver, for whoever has the link: no session needed. Takes `Range` |
| `GET /api/doctor` | → `Check[]` |
| `GET /api/bundle` | → zip |
| `GET /api/config`, `PUT /api/config/settings` | → `Config`; `Settings` → 204. What is left out stays as it was. `downloads` is what Cefiro does by itself and is missing until somebody chooses; `intelNews` adds Intel's list of drivers |
| `POST /api/plans` | `PlanRequest` → `Plan` |
| `POST /api/plans/{id}/apply` | `{acks: string[], phrase: string}` → `Job` |
| `GET /api/jobs`, `GET /api/jobs/{id}` | → `Job[]` without logs; `Job` |
| `POST /api/jobs/{id}/cancel` | → 204 |
| `POST /api/demo/{action}` | only with a simulated machine: `vms-off`, `vms-on`, `reboot`, `powercut` → 204 |
| `GET /api/audit` | → `Job[]`, newest first, from earlier sessions too |

`PlanRequest` is `{kind, gpu?, ...}`:

| kind | fields |
|---|---|
| `sriov.apply` | `gpu`, `sriov: SRIOVConfig`. `paceMs` is the turn that the person takes as the normal one: the page shows the priorities against it, the card never gets it, and it is missing when nobody has said it |
| `sriov.disable` | `gpu` |
| `tuning.apply` | `gpu`, `tuning: TuningConfig` (empty: back to defaults). `holdTemp` is the temperature (°C) that Cefiro keeps the card under while it runs; the boot service does not apply it |
| `firmware.flash` | `gpu`, `images: string[]` (SHA-256) |
| `firmware.fetch`, `driver.fetch` | `source`: the id of a firmware package, or that of a Windows driver |
| `firmware.backup` | `gpu` |
| `fwupd.guard` | `block: bool` |
| `boot.mode` | `gpu`, `mode` (`xe`, `sriov`, `vfio` or `none`), `params?: {[param]: bool}` for the kernel options to change in the same go, `preset?`: the split to create from the next boot on, instead of the saved one. Its plan carries what `sriov.apply` would say about that split, and names what it replaces. Until the restart, `sriov.staged` of the card is true and `sriov.drift` stays empty. With another mode chosen afterwards, `staged` is false and the split is kept for when the card goes back to `sriov`. `sriov.other` is true when there are partitions now and the saved split is another one, in number, memory or turns, that is not just waiting for the restart; which driver each has does not count. `sriov.broken`: some were made halfway and do not work, and applying makes them all again. `ours` of the card in `boot.cards`: it is Cefiro's service that splits it at boot, not a script of the person. When an FWDATA that may leave fewer partitions waits for the restart, the plan has the notice `fwdata-waits`, and is blocked if the split will not fit. The notice about another card is `fwdata-waits-{bdf}`: the machine restarts whole. If a card does not tell about its firmware within a few seconds, a plan that ends in a restart has `fwdata-unread` or `fwdata-unread-{bdf}` instead. `firmware.flash` and `sriov.apply` carry it too |
| `boot.params` | `params: {[param]: bool}`. Also with `fwdata-waits` |
| `boot.service` | `install: bool` |
| `boot.cleanup` | none: removes the reservations in `BootState.stale` |

If a reviewed decision, card configuration or pending firmware changes, applying the plan may return HTTP 409.
Request a new plan and review its notices again. A job can finish with `failed` after a local save if the boot
service copy is still pending. Its error explains which copy succeeded.

`Plan.after` says what a plan needs to take effect: `none`, `next` (it shows at the next boot, whenever that is), `reboot`
or `coldboot` (switched off, with the power cut for 30 seconds).
