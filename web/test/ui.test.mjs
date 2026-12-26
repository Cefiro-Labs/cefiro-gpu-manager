// What the UI must do when the machine changes behind it. It drives a browser, so it
// needs a demo running and Playwright, which is not a dependency of the UI:
//   docker run -d --name demo -e CEFIRO_GPU_MANAGER_DEMO=1 cefiro-gpu-manager
//   docker run --rm --network container:demo -v "$PWD/web/test":/src:ro mcr.microsoft.com/playwright:v1.63.0-noble \
//     sh -c 'mkdir /w && cd /w && npm i playwright@1.63.0 && cp /src/* . && node --test'
import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { chromium } from 'playwright'
import { Fake, Reply } from './fake.mjs'

let browser
before(async () => (browser = await chromium.launch()))
after(() => browser.close())

/** Opens a page of the UI on a machine that the test controls. */
function ui(name, hash, run, { setup = () => {}, login = false, ...context } = {}) {
  test(name, { timeout: 60_000 }, async () => {
    const f = await Fake.start()
    const ctx = await browser.newContext({ viewport: { width: 1360, height: 900 }, locale: 'es-ES', ...context })
    const p = await ctx.newPage()
    p.setDefaultTimeout(5000)
    const errors = []
    p.on('pageerror', (e) => errors.push(String(e)))
    try {
      await setup(f)
      await p.goto(`${f.url}/#/${hash}`)
      if (!login) await until(() => f.connected, true)
      await run(p, f)
      assert.deepEqual(errors, [])
    } finally {
      await ctx.close()
      f.close()
    }
  })
}
const sleep = (ms) => new Promise((ok) => setTimeout(ok, ms))
/** Waits until something is true, and says what it was if it never is. */
async function until(get, want, what = '') {
  let v
  for (let i = 0; i < 50; i++) {
    v = await get()
    if (JSON.stringify(v) === JSON.stringify(want)) return
    await sleep(100)
  }
  assert.deepEqual(v, want, what)
}
const seen = (l) => l.first().waitFor({ state: 'visible' })
const x = (es, en = es) => ({ es, en })
const b50 = '0000:03:00.0'
const job = (o) => ({ id: 'J1', title: x('Un cambio'), status: 'running', noCancel: false, steps: [], log: [], after: 'none', afterDo: [], started: new Date().toISOString(), ...o })
const done = (o) => job({ status: 'done', finished: new Date().toISOString(), ...o })
const plan = (o) => ({ id: 'P1', gpu: b50, title: x('Un plan'), summary: x(''), risk: 'safe', notices: [], changes: [], steps: [], after: 'none', afterDo: [], rollback: x(''), created: '', expires: '', ...o })

/** Applies whatever the page proposes: the state changes only when the job ends, and takes a moment to be read. */
async function apply(p, f, button, edit = () => {}) {
  let kind
  f.answers['POST plans'] = (_, q) => plan({ kind: (kind = q.kind) })
  f.answers['POST plans/P1/apply'] = () => job({ kind, gpu: b50 })
  await button.click()
  await p.getByRole('button', { name: 'Aplicar', exact: true }).click()
  await seen(p.getByText('Seguir en segundo plano'))
  f.state = structuredClone(f.state)
  edit(f.state)
  f.answers['GET state'] = async () => (await sleep(300), f.state)
  f.send('job', done({ kind, gpu: b50, log: [{ time: '', step: 0, kind: 'out', text: 'ok' }] }))
  await p.getByText('Cerrar', { exact: true }).click()
}
/** Everything that happens by itself while a person edits. */
async function meanwhile(p, f) {
  f.change((s) => {
    s.gpus[0].runtime = 'suspended'
    s.gpus[0].vfs[2].users[0].running = false
  })
  await sleep(400)
  f.send('job', done({ id: 'other', kind: 'firmware.fetch' }))
  await sleep(400)
  f.drop()
  await seen(p.getByText('Sin conexión con Cefiro'))
  f.back()
  await p.getByText('Sin conexión con Cefiro').waitFor({ state: 'detached' })
  await sleep(600)
}

/** The four parts, one by one. Leaves the profile's choices out unless they are wanted. */
async function custom(p, keep = false) {
  await p.locator('.choices input[value=custom]').check()
  await seen(p.locator('.parts article'))
  if (!keep) while (await p.locator('.cand input[aria-label^="Elegir"]:checked').count()) await p.locator('article').filter({ has: p.locator('.cand input[aria-label^="Elegir"]:checked') }).first().locator('input[aria-label^="Dejar"]').click()
}
const byHand = (p) => p.locator('summary').filter({ hasText: 'Ajustarlo a mano' }).click()
/** What Overview shows of a card. */
const panel = (p, n = 0) => p.locator('section.panel').filter({ has: p.locator('.facts') }).nth(n)
const count = (p) => p.locator('.count').inputValue()
const discard = (p) => p.getByRole('button', { name: 'Descartar cambios' })
/** On Partitions, with a split that is not saved yet, it says that it saves it. */
const review = (p) => p.getByRole('button', { name: /Revisar y aplicar|Guardar este reparto/ })

ui('partitions: a draft survives what happens in the background', 'partitions', async (p, f) => {
  await p.getByLabel('Añadir una').click()
  await p.getByLabel('Nombre de la partición 1').fill('salon')
  await meanwhile(p, f)
  assert.equal(await count(p), '4')
  assert.equal(await p.getByLabel('Nombre de la partición 1').inputValue(), 'salon')
  await discard(p).click()
  assert.equal(await count(p), '3')
  assert.equal(await discard(p).count(), 0)
})

ui('partitions: an untouched page follows the machine', 'partitions', async (p, f) => {
  await until(() => count(p), '3')
  f.change((s) => s.gpus[0].vfs.pop())
  await until(() => count(p), '2')
  assert.equal(await discard(p).count(), 0)
  // Also after an edit that was thrown away.
  await p.getByLabel('Añadir una').click()
  f.change((s) => (s.gpus[0].vfs[0].label = 'uno'))
  await sleep(400)
  assert.equal(await count(p), '3')
  await discard(p).click()
  f.change((s) => s.gpus[0].vfs.pop())
  await until(() => count(p), '1')
})

ui('partitions: after applying, the page shows the new split with nothing pending', 'partitions', async (p, f) => {
  await p.getByLabel('Añadir una').click()
  await apply(p, f, review(p), (s) => {
    const v = s.gpus[0].vfs
    v.push({ ...structuredClone(v[0]), n: 4, bdf: '0000:03:00.4', vram: 1088 * 2 ** 20, users: [], label: 'nueva' }) // not the size asked for: the driver rounds
  })
  await until(() => p.getByLabel('Nombre de la partición 4').inputValue(), 'nueva')
  assert.equal(await p.getByLabel('Memoria de la partición 4').inputValue(), '1088')
  assert.equal(await discard(p).count(), 0)
})

ui('partitions: a change that failed leaves the draft to try again', 'partitions', async (p, f) => {
  await p.getByLabel('Añadir una').click()
  f.send('job', done({ kind: 'sriov.apply', gpu: b50, status: 'failed', error: x('no') }))
  await sleep(500)
  assert.equal(await count(p), '4')
})

ui('partitions: says when the two units have different turns', 'partitions', async (p, f) => {
  await until(() => count(p), '3')
  assert.equal(await p.getByText('tienen turnos distintos').count(), 0)
  f.change((s) => (s.gpus[0].sriov.turnsDiffer = true))
  await seen(p.getByText('Al aplicar, las dos se quedan con los que pongas en esta página'))
})

/** The card has gone from 24 partitions to 2 with a split of 5 saved. */
const misfit = {
  setup: (f) => {
    const g = f.state.gpus[0]
    const vf = { vramMib: 2048, quantumMs: 16, timeoutUs: 16000, driver: 'vfio-pci', label: '' }
    Object.assign(g, { totalVfs: 2, hwTotalVfs: 2, numVfs: 0, vfs: [] })
    Object.assign(g.sriov, { barFor: [16 * 2 ** 30, 8 * 2 ** 30], desired: { vfs: Array(5).fill(vf), hostQuantumMs: 16, hostTimeoutUs: 16000 }, drift: [x('Guardaste un reparto en 5 VF y ahora mismo hay 0.')] })
    Object.assign(f.state.boot.cards[0], { now: 'xe', next: 'sriov', conflicts: [] })
  },
}
ui('partitions: a saved split that no longer fits says so, and can be changed', 'partitions', async (p, f) => {
  await seen(p.getByText('Tu reparto guardado usa 5 particiones y la tarjeta solo admite 2'))
  assert.equal(await p.getByText('cada ventana es de').count(), 0, 'the size of a window that will not exist')
  assert.equal(await p.getByText('Guardaste un reparto en 5 VF').count(), 0)
  assert.equal(await review(p).isDisabled(), true)
  await p.getByLabel('Quitar una').click()
  assert.equal(await count(p), '2')
  f.answers['POST plans'] = () => plan({ kind: 'sriov.apply' })
  await review(p).click()
  await seen(p.getByText('Un plan'))
  assert.equal(f.asked('POST', 'plans')[0].body.sriov.vfs.length, 2)
}, misfit)

ui('partitions: a saved split can be removed when there are no partitions', 'partitions', async (p, f) => {
  await apply(p, f, p.getByRole('button', { name: 'Quitar el reparto guardado' }), (s) => ((s.gpus[0].sriov.desired = null), (s.gpus[0].sriov.drift = [])))
  assert.deepEqual(f.asked('POST', 'plans')[0].body, { kind: 'sriov.disable', gpu: b50 })
  await until(() => count(p), '0')
  assert.equal(await p.getByText('Tu reparto guardado').count(), 0)
}, misfit)

ui('boot: does not promise a split that no longer fits', 'boot', async (p) => {
  await seen(p.getByText('Tu reparto guardado usa 5 particiones y la tarjeta solo admite 2'))
  assert.equal(await p.getByText('Hay un cambio esperando al reinicio').count(), 0)
}, misfit)

ui('boot: what is picked survives, and goes away once applied', 'boot', async (p, f) => {
  const vfio = p.locator('input[value=vfio]')
  const option = p.locator('.params input:not(:disabled):not(:checked)').first()
  await vfio.check()
  await byHand(p)
  await option.check()
  const row = await p.locator('.params li').filter({ has: p.locator('input:checked') }).allInnerTexts()
  await meanwhile(p, f)
  assert.equal(await vfio.isChecked(), true)
  assert.deepEqual(await p.locator('.params li').filter({ has: p.locator('input:checked') }).allInnerTexts(), row)
  await apply(p, f, review(p).first(), (s) => (s.boot.cards[0].next = 'none'))
  await until(() => p.locator('input[value=none]').isChecked(), true)
  assert.equal(await review(p).count(), 2, 'the options of the kernel were not applied yet')
})

ui('firmware: what is picked survives, and goes away once written', 'firmware', async (p, f) => {
  const picked = p.locator('.cand input[aria-label^="Elegir"]:checked')
  await custom(p)
  await p.getByRole('radio', { name: 'Elegir 21.1182' }).check()
  await meanwhile(p, f)
  await seen(p.getByText('1 de 4 piezas elegidas'))
  assert.equal(await picked.count(), 1)
  await apply(p, f, p.getByText('Revisar qué cambiaría'))
  await p.getByText('1 de 4 piezas elegidas').waitFor({ state: 'detached' })
  assert.equal(await picked.count(), 0)
})

ui('tuning: edits survive, and an untouched page follows the machine', 'tuning', async (p, f) => {
  const max = p.getByRole('spinbutton', { name: 'Máxima' })
  await seen(max)
  let clock = 2000
  f.answers[`GET gpus/${b50}/tuning`] = (t) => ((t.clockMax.value = clock), (t.fan.supported = true), t)
  f.drop()
  await seen(p.getByText('Sin conexión con Cefiro'))
  f.back()
  await until(() => max.inputValue(), '2000')
  await max.fill('1900')
  await p.getByLabel('Mi curva').check()
  await meanwhile(p, f)
  assert.equal(await max.inputValue(), '1900')
  assert.equal(await p.getByLabel('Mi curva').isChecked(), true)
  clock = 1950
  await apply(p, f, review(p))
  await until(() => max.inputValue(), '1950')
  assert.equal(await discard(p).count(), 0)
})

/** What the page asked to change. */
async function asked(p, f, button) {
  f.answers['POST plans'] = () => plan({ kind: 'tuning.apply' })
  await button.click()
  await seen(p.getByText('Un plan'))
  return f.asked('POST', 'plans').at(-1).body
}
const goal = (p, name) => p.getByRole('radio', { name })
const box = (p, name) => p.getByRole('spinbutton', { name })

ui('tuning: a goal fills in the values, and moving one leaves the goal', 'tuning', async (p, f) => {
  await seen(goal(p, 'Todo el rendimiento'))
  assert.equal(await goal(p, 'Todo el rendimiento').isChecked(), true)
  assert.equal(await review(p).isDisabled(), true, 'there is nothing to apply')
  await goal(p, 'Gastar menos').check()
  assert.equal(await box(p, 'Consumo máximo').inputValue(), '45')
  await seen(p.locator('.changes').getByText('70 W'))
  await box(p, 'Consumo máximo').fill('50')
  assert.equal(await goal(p, 'A medida').isChecked(), true)
  await goal(p, 'Gastar menos').check()
  assert.deepEqual(await asked(p, f, review(p)), { kind: 'tuning.apply', gpu: b50, tuning: { powerCap: 45, powerProfile: 'power_saving' } })
  await p.getByRole('button', { name: 'Cancelar' }).click()
  await goal(p, 'Todo el rendimiento').check()
  assert.equal(await p.locator('.changes').count(), 0)
  await goal(p, 'A medida').check()
  assert.equal(await goal(p, 'A medida').isChecked(), true)
  assert.equal(await box(p, 'Consumo máximo').inputValue(), '70')
})

ui('tuning: Cefiro holds a temperature, and says what it is doing', 'tuning', async (p, f) => {
  await p.getByLabel('Limitar temperatura con Cefiro').check()
  assert.equal(await goal(p, 'Mantenerla en unos 70').isChecked(), true)
  await box(p, 'No pasar de').fill('')
  await box(p, 'No pasar de').fill('65')
  assert.deepEqual((await asked(p, f, review(p))).tuning, { holdTemp: 65 })
  await p.getByRole('button', { name: 'Cancelar' }).click()
  f.answers[`GET gpus/${b50}/tuning`] = (t) => ((t.hold.value = 65), (t.desired = { holdTemp: 65 }), t)
  await apply(p, f, review(p))
  await until(() => p.locator('.changes').count(), 0)
  assert.equal(await box(p, 'No pasar de').inputValue(), '65')
  const sample = (cap, c) => ({ t: Date.now(), bdf: b50, mode: 'live', temps: [{ key: 'pkg', c }], fans: [], power: { card: cap, pkg: null, vram: null, cap }, gts: [], vram: { total: 1, used: 0, mhz: null, gbps: null }, engines: [], funcs: [], pcie: { rxMbps: null, txMbps: null }, clients: [] })
  for (const [cap, c, says] of [[52, 65, 'limita el consumo a 52 W'], [60, 74, 'Está bajando el consumo'], [35, 74, 'ya está al mínimo'], [70, 50, 'no hace falta bajar nada']]) {
    f.send('sample', sample(cap, c))
    await seen(p.getByText(says))
  }
  f.send('sample', { ...sample(70, 74), t: Date.now() + 1 })
  await seen(p.getByText('todavía no ha bajado'))
  await p.getByLabel('Limitar temperatura con Cefiro').uncheck()
  assert.deepEqual((await asked(p, f, review(p))).tuning, {})
})

ui('tuning: tells what is missing, and notices when it no longer is', 'tuning', async (p, f) => {
  await seen(p.getByText('Linux 7.5 o posterior'))
  await p.getByText('El límite de la propia tarjeta').click()
  await seen(p.getByText('Un driver xe modificado'))
  assert.match(await p.getByRole('link', { name: 'Ver el proyecto' }).getAttribute('href'), /^https:/)
  f.answers[`GET gpus/${b50}/tuning`] = (t) => {
    t.fan.supported = true
    t.guide.needs.fan = [{ id: 'kernel', status: 'ok', title: x('Linux 7.5 o posterior'), detail: x('') }]
    t.guide.needs.power.push({ id: 'rival', status: 'warn', title: x('Que nadie más ajuste la tarjeta'), detail: x(''), commands: ['systemctl disable --now lactd'] })
    return t
  }
  await p.getByRole('button', { name: 'Comprobar otra vez' }).click()
  await seen(p.getByLabel('Mi curva'))
  assert.equal(await p.getByText('Linux 7.5 o posterior').count(), 0)
  await seen(p.getByText('systemctl disable --now lactd'))
  await seen(p.getByText('Con un aviso'))
})

ui('tuning: offers the boot service when the values would be forgotten', 'tuning', async (p, f) => {
  const install = p.getByRole('button', { name: 'Instalar el servicio de arranque' })
  await p.getByLabel('Limitar temperatura con Cefiro').check()
  await seen(p.getByText('mientras esté en marcha'))
  assert.equal(await install.count(), 0, 'the temperature does not need it')
  await goal(p, 'Gastar menos').check()
  assert.deepEqual(await asked(p, f, install), { kind: 'boot.service', install: true })
  await p.getByRole('button', { name: 'Cancelar' }).click()
  f.change((s) => (s.boot.service = { ...s.boot.service, installed: true, enabled: true }))
  await seen(p.getByText('El servicio de arranque repite'))
  assert.equal(await install.count(), 0)
  f.change((s) => (s.boot.service.failed = true))
  await seen(p.getByText('falló en el último arranque'))
}, { setup: (f) => f.change((s) => (s.boot.service = { ...s.boot.service, installed: false, enabled: false })) })

ui('tuning: a card out of reach says where to solve it', 'tuning', async (p) => {
  await seen(p.getByText('Ahora no se puede ajustar'))
  await p.getByRole('link', { name: 'Ir a Arranque' }).click()
  await until(() => p.evaluate(() => location.hash), '#/boot')
}, { setup: (f) => (f.answers[`GET gpus/${b50}/tuning`] = (t) => ({ ...t, available: false, reason: x('La lleva vfio-pci'), guide: { goals: [], needs: { card: [{ id: 'driver', status: 'missing', title: x('Que el host se quede con la tarjeta'), detail: x(''), page: 'boot' }] } } })) })

ui('tuning: what was saved and is not in force can be applied again', 'tuning', async (p, f) => {
  await seen(p.getByText('pediste 60 y está en 70'))
  assert.deepEqual((await asked(p, f, p.getByRole('button', { name: 'Volver a aplicar lo guardado' }))).tuning, { powerCap: 60 })
  await p.getByRole('button', { name: 'Cancelar' }).click()
  await seen(p.getByText('Falta el servicio de arranque'))
  await box(p, 'Consumo máximo').fill('50')
  await seen(p.getByText('Al aplicar esto se olvida lo que guardaste'))
  await box(p, 'Consumo máximo').fill('60')
  await until(() => p.getByText('Al aplicar esto se olvida lo que guardaste').count(), 0)
}, { setup: (f) => (f.answers[`GET gpus/${b50}/tuning`] = (t) => ({ ...t, desired: { powerCap: 60 }, drift: [x('Consumo máximo (W): pediste 60 y está en 70.')] })) })

ui('tuning: applying what was saved leaves out what is no longer possible', 'tuning', async (p, f) => {
  const button = p.getByRole('button', { name: 'Volver a aplicar lo guardado' })
  await seen(p.getByText('se olvida lo que ahora no se puede ajustar'))
  assert.deepEqual((await asked(p, f, button)).tuning, { powerCap: 60 })
  await p.getByRole('button', { name: 'Cancelar' }).click()
  await box(p, 'Máxima').fill('2000')
  await seen(p.getByText('Al aplicar esto se olvida lo que guardaste'))
  assert.equal(await button.count(), 0, 'it would throw the edit away')
  await box(p, 'Consumo máximo').fill('60')
  await seen(p.getByText('Al aplicar esto se olvida lo que guardaste')) // the limit of the card
}, { setup: (f) => (f.answers[`GET gpus/${b50}/tuning`] = (t) => ({ ...t, desired: { powerCap: 60, tempLimit: 90 }, drift: [x('Límite de la propia tarjeta (°C): pediste 90 y ahora no se puede ajustar.')] })) })

ui('tuning: a temperature that cannot be kept offers nothing that would not help', 'tuning', async (p) => {
  await seen(p.getByText('Cefiro no puede mantener lo que guardaste'))
  assert.equal(await p.getByRole('button', { name: 'Volver a aplicar lo guardado' }).count(), 0)
}, { setup: (f) => (f.answers[`GET gpus/${b50}/tuning`] = (t) => ({ ...t, hold: { ...t.hold, value: 60, failing: true }, desired: { holdTemp: 60 }, drift: [x('Temperatura: Cefiro no consigue bajar el consumo.')] })) })

ui('tuning: a value that another program left is not changed by passing through', 'tuning', async (p, f) => {
  await until(() => box(p, 'Máxima').inputValue(), '2325')
  await box(p, 'Máxima').focus()
  await box(p, 'Consumo máximo').focus()
  await box(p, 'Máxima').focus()
  assert.equal(await p.locator('.changes').count(), 0)
  assert.equal(await p.getByText('Para que dure').count(), 0, 'nobody saved it')
  await p.getByLabel('Limitar temperatura con Cefiro').check()
  assert.deepEqual((await asked(p, f, review(p))).tuning, { holdTemp: 70, clockMax: 2325, powerCap: 35 })
}, { setup: (f) => (f.answers[`GET gpus/${b50}/tuning`] = (t) => ((t.clockMax.value = 2325), (t.powerCap.value = 30), t)) })

ui('tuning: the fan curve can be moved with a finger on a phone', 'tuning', async (p) => {
  await p.setViewportSize({ width: 390, height: 800 })
  await p.getByLabel('Mi curva').check()
  const point = p.getByRole('slider', { name: 'Punto 2' })
  await point.scrollIntoViewIfNeeded()
  const a = await point.boundingBox()
  assert.ok(a.width >= 15, `${a.width} px`)
  const [x0, y0] = [a.x + a.width / 2 + 12, a.y + a.height / 2 - 8]
  const was = await point.getAttribute('aria-valuenow')
  await p.mouse.move(x0, y0)
  await p.mouse.down()
  await p.mouse.move(x0, y0 - 30, { steps: 4 })
  await p.mouse.up()
  assert.ok(Number(await point.getAttribute('aria-valuenow')) > Number(was) + 10)
}, { setup: (f) => (f.answers[`GET gpus/${b50}/tuning`] = (t) => ((t.fan.supported = true), t)) })

ui('tuning: a number box takes only numbers that make sense', 'tuning', async (p) => {
  const max = box(p, 'Máxima')
  await max.fill('')
  assert.equal(await p.locator('.changes').count(), 0)
  await max.blur()
  assert.equal(await max.inputValue(), '2600')
  await max.fill('24')
  assert.equal(await p.getByText('no puede superar a la máxima').count(), 0)
  await max.fill('2400')
  await seen(p.locator('.changes').getByText('2400 MHz'))
  await max.fill('1000')
  await seen(p.getByText('La mínima, ahora en 1200 MHz'))
  assert.equal(await review(p).isDisabled(), true)
  await box(p, 'Consumo máximo').fill('20')
  await box(p, 'Consumo máximo').blur()
  assert.equal(await box(p, 'Consumo máximo').inputValue(), '35')
})

ui('tuning: what was moved and hidden again is not a change', 'tuning', async (p, f) => {
  const hold = p.getByLabel('Limitar temperatura con Cefiro')
  await hold.check()
  await box(p, 'No pasar de').fill('60')
  await hold.uncheck()
  f.answers[`GET gpus/${b50}/tuning`] = (t) => ((t.powerCap.value = 45), t)
  await p.getByRole('button', { name: 'Comprobar otra vez' }).click()
  await until(() => box(p, 'Consumo máximo').inputValue(), '45')
  assert.equal(await p.locator('.changes').count(), 0)
  // The same when it was turned off here and somewhere else.
  const reads = async (value, cap) => {
    f.answers[`GET gpus/${b50}/tuning`] = (t) => ((t.powerCap.value = cap), (t.hold.value = value), t)
    await p.getByRole('button', { name: 'Comprobar otra vez' }).click()
  }
  await reads(65, 45)
  await until(() => hold.isChecked(), true)
  await hold.uncheck()
  await reads(0, 45)
  await until(() => p.locator('.changes').count(), 0)
  await reads(0, 55)
  await until(() => box(p, 'Consumo máximo').inputValue(), '55')
  assert.equal(await p.locator('.changes').count(), 0)
})

ui('settings: shows what is saved, and an unsaved choice survives', 'settings', async (p, f) => {
  await until(() => p.locator('.temp').inputValue(), '77')
  await p.locator('input[value=always]').check()
  await meanwhile(p, f)
  assert.equal(await p.locator('input[value=always]').isChecked(), true)
}, { setup: (f) => (f.answers['GET config'] = (c) => ((c.settings.alertTempC = 77), c)) })

ui('monitor: the charts are not read from scratch when the state changes', 'monitor', async (p, f) => {
  await seen(p.locator('main figure svg'))
  const before = f.asked('GET', `gpus/${b50}/history`).length
  for (let i = 0; i < 10; i++) (f.send('state'), await sleep(60))
  assert.ok(f.asked('GET', `gpus/${b50}/history`).length - before <= 2)
})

const cold = [{ code: 'coldboot', level: 'warn', title: x('Apaga y corta la corriente'), body: x('30 segundos'), fix: x('') }]
const flash = { kind: 'firmware.flash', gpu: b50, steps: [{ title: x('Escribir'), status: 'running', progress: 0.5 }] }

ui('a job that ends while the connection is down shows its ending', 'firmware', async (p, f) => {
  await seen(p.getByRole('heading', { name: /Biblioteca/ }))
  f.send('job', job({ ...flash, noCancel: true, log: [{ time: '', step: 0, kind: 'cmd', text: 'igsc' }] }))
  await p.locator('.running').click()
  await seen(p.getByText('No apagues ni reinicies el host'))
  f.drop()
  const end = done({ ...flash, steps: [{ title: x('Escribir'), status: 'done', progress: 1 }], after: 'coldboot', afterDo: cold })
  f.answers['GET jobs'] = () => [end]
  f.answers['GET jobs/J1'] = () => ({ ...end, log: [{ time: '', step: 0, kind: 'out', text: 'todo el registro' }] })
  await sleep(500)
  f.back()
  await seen(p.getByText('Lo que falta por hacer'))
  await seen(p.getByText('Apaga y corta la corriente'))
  assert.equal(await p.getByText('No apagues ni reinicies el host').count(), 0)
  await p.getByText('Registro', { exact: true }).click()
  await seen(p.getByText('todo el registro'))
})

const running = { setup: (f) => (f.answers['GET jobs'] = () => [job(flash)]) }
ui('a job still running keeps its log after a break, and an old list does not revive one that ended', 'firmware', async (p, f) => {
  await seen(p.getByText('Seguir en segundo plano'))
  f.send('job', job({ ...flash, log: [{ time: '', step: 0, kind: 'cmd', text: 'igsc fw update' }] }))
  await seen(p.getByText('igsc fw update'))
  f.drop()
  await sleep(300)
  f.answers['GET jobs'] = async () => (await sleep(700), [job(flash)])
  f.back()
  await until(() => p.getByText('Sin conexión con Cefiro').count(), 0)
  assert.equal(await p.getByText('igsc fw update').count(), 1)
  f.send('job', done({ ...flash, log: [{ time: '', step: 0, kind: 'cmd', text: 'igsc fw update' }] }))
  await seen(p.getByText('Hecho', { exact: true }))
  await sleep(900)
  assert.equal(await p.getByText('Hecho', { exact: true }).count(), 1)
}, running)

/** Cefiro restarts and knows nothing about the job on screen. */
async function lose(f) {
  f.drop()
  f.answers['GET jobs'] = () => []
  f.answers['GET audit'] = () => []
  await sleep(300)
  f.back()
}
const dialog = (p) => p.locator('dialog')
const doing = (o) => ({ setup: (f) => (f.answers['GET jobs'] = () => [job(o)]) })
const onScreen = (p) => seen(p.getByText('Seguir en segundo plano'))
const background = async (p) => {
  await p.getByText('Seguir en segundo plano').click()
  await seen(p.locator('.running'))
}
ui('a job that the server lost in a restart does not stay running', 'overview', async (p, f) => {
  await onScreen(p)
  await lose(f)
  await seen(dialog(p).getByRole('alert').getByText('Mira cómo está la tarjeta antes de repetirlo'))
}, doing({ ...flash, kind: 'sriov.apply' }))

ui('a download that a restart cut says nothing about the card', 'firmware', async (p, f) => {
  await onScreen(p)
  await lose(f)
  await seen(dialog(p).getByRole('alert').getByText('Cefiro se ha reiniciado antes de que acabara la descarga'))
  assert.doesNotMatch(await dialog(p).innerText(), /tarjeta/)
}, doing({ ...flash, kind: 'firmware.fetch', gpu: undefined }))

ui('a write that Cefiro lost sight of may still be going on', 'firmware', async (p, f) => {
  await seen(dialog(p).getByText('No apagues ni reinicies el host'))
  await background(p)
  let writing = true
  f.answers[`GET gpus/${b50}/firmware`] = (w) => ({ ...w, writing, ...(writing && { available: false, reason: x('Se está escribiendo su firmware ahora mismo.') }) })
  await lose(f)
  await seen(dialog(p).locator('.notice.warn').getByText('Cefiro se ha reiniciado mientras se escribía el firmware. La escritura puede seguir en marcha: no apagues ni reinicies el host. La página Firmware dice cuándo ha terminado.'))
  assert.equal(await dialog(p).getByRole('alert').count(), 0)
  assert.equal(await dialog(p).getByText('No se ha completado').count(), 0)
  assert.equal(await dialog(p).locator('li.failed, li.running').count(), 0)
  await dialog(p).getByText('Cerrar', { exact: true }).click()
  const busy = p.getByText('Se está escribiendo su firmware ahora mismo')
  await seen(busy)
  await p.reload() // or opened somewhere else: this page never saw the job
  await seen(busy)
  await sleep(6000) // it has looked once already
  writing = false // nobody tells: the page has to look
  await busy.waitFor({ state: 'detached', timeout: 10_000 })
  const asked = f.asked('GET', `gpus/${b50}/firmware`).length
  await sleep(6000)
  assert.equal(f.asked('GET', `gpus/${b50}/firmware`).length, asked, 'it goes on asking')
}, doing({ ...flash, noCancel: true }))

const split = { kind: 'sriov.apply', gpu: b50, title: x('Repartir la tarjeta') }
ui('a job left in the background that fails says so', 'partitions', async (p, f) => {
  await background(p)
  f.send('job', done({ ...split, status: 'failed', error: x('el kernel no ha podido') }))
  await seen(dialog(p).getByText('el kernel no ha podido'))
}, doing(split))

ui('a job left in the background shows what is left to do, but only once', 'firmware', async (p, f) => {
  await background(p)
  f.send('job', done({ ...flash, afterDo: cold }))
  await seen(dialog(p).getByText('Apaga y corta la corriente'))
  await dialog(p).getByText('Cerrar', { exact: true }).click()
  f.drop()
  await seen(p.getByText('Sin conexión con Cefiro'))
  f.back()
  await p.getByText('Sin conexión con Cefiro').waitFor({ state: 'detached' })
  await sleep(500)
  assert.equal(await dialog(p).count(), 0)
}, doing(flash))

ui('a job left in the background that ends well does not interrupt, and neither does somebody else’s', 'partitions', async (p, f) => {
  await background(p)
  f.send('job', done(split))
  f.send('job', done({ ...split, id: 'J2', status: 'failed', error: x('no') })) // this page never saw it running
  await p.locator('.running').waitFor({ state: 'detached' })
  await sleep(500)
  assert.equal(await dialog(p).count(), 0)
}, doing(split))

ui('a job that fails while a plan is being read waits for its turn', 'partitions', async (p, f) => {
  await background(p)
  f.answers['POST plans'] = () => plan({ kind: 'sriov.apply' })
  await review(p).click()
  await seen(dialog(p).getByText('Un plan'))
  f.send('job', done({ ...split, status: 'failed', error: x('el kernel no ha podido') }))
  await sleep(500)
  assert.equal(await dialog(p).count(), 1)
  await seen(dialog(p).getByText('Un plan'))
  await p.getByRole('button', { name: 'Cancelar' }).click()
  await seen(dialog(p).getByText('el kernel no ha podido'))
}, doing(split))

ui('a job that fails before its dialog opens is told once', 'partitions', async (p, f) => {
  const end = done({ ...split, status: 'failed', error: x('el kernel no ha podido') })
  f.answers['POST plans'] = () => plan({ kind: 'sriov.apply' })
  f.answers['POST plans/P1/apply'] = async () => {
    f.send('job', job(split))
    f.send('job', end)
    await sleep(400)
    return end
  }
  await review(p).click()
  await p.getByRole('button', { name: 'Aplicar', exact: true }).click()
  await seen(dialog(p).getByText('el kernel no ha podido'))
  await dialog(p).getByText('Cerrar', { exact: true }).click()
  await sleep(500)
  assert.equal(await dialog(p).count(), 0)
})

const unreachable = (p) => p.getByRole('alert').getByText('No hay conexión con Cefiro')
ui('the notice about the lost connection goes away with it', 'partitions', async (p, f) => {
  await p.route('**/api/plans', (r) => r.abort())
  f.drop()
  await review(p).click()
  await seen(unreachable(p))
  f.back()
  await until(() => unreachable(p).count(), 0)
})

ui('the notice about the lost connection goes away with any answer, although the stream never broke', 'partitions', async (p, f) => {
  await p.context().setOffline(true)
  await review(p).click()
  await seen(unreachable(p))
  assert.equal(await p.getByText('Sin conexión con Cefiro').count(), 0)
  await p.context().setOffline(false)
  f.send('state')
  await until(() => unreachable(p).count(), 0)
})

ui('a page opened without a connection is read when it is back, although the stream never broke', 'partitions', async (p, f) => {
  f.answers['GET doctor'] = async (d) => (await sleep(5500), d) // slower than the next try
  await p.context().setOffline(true)
  await p.getByRole('link', { name: 'Diagnóstico' }).click()
  await seen(unreachable(p))
  await p.context().setOffline(false)
  await unreachable(p).waitFor({ state: 'detached', timeout: 15_000 })
  assert.equal(f.asked('GET', 'doctor').length, 1)
})

ui('the notice about the lost connection is shown once, although the page fails too', 'partitions', async (p) => {
  await p.context().setOffline(true)
  await review(p).click()
  await seen(unreachable(p))
  const failed = p.waitForEvent('requestfailed', (r) => r.url().endsWith('/doctor'))
  await p.getByRole('link', { name: 'Diagnóstico' }).click()
  await failed
  await sleep(200)
  assert.equal(await unreachable(p).count(), 1)
  // Once read, the page still has to say why it is empty.
  await p.getByRole('button', { name: 'Entendido' }).click()
  await p.getByRole('button', { name: 'Entendido' }).waitFor({ state: 'detached' })
  assert.equal(await unreachable(p).count(), 1)
})

ui('any other error stays until it is read', 'partitions', async (p, f) => {
  f.answers['POST plans'] = () => new Reply(409, { error: x('Hay otro cambio en marcha.') })
  await review(p).click()
  const other = p.getByRole('alert').getByText('Hay otro cambio en marcha.')
  await seen(other)
  f.drop()
  await seen(p.getByText('Sin conexión con Cefiro'))
  f.back()
  await p.getByText('Sin conexión con Cefiro').waitFor({ state: 'detached' })
  await sleep(300)
  assert.equal(await other.count(), 1)
})

const empty = done({ kind: 'sriov.apply', gpu: b50 })
ui('a finished job without a log is asked for once', 'settings', async (p, f) => {
  await p.getByRole('button', { name: 'Un cambio' }).click()
  await seen(p.getByText('No hace falta nada más'))
  await sleep(700)
  assert.equal(f.asked('GET', 'jobs/J1').length, 1)
}, { setup: (f) => ((f.answers['GET audit'] = () => [empty]), (f.answers['GET jobs/J1'] = () => empty)) })

const hot = (c, on) => ({ t: Date.now(), bdf: b50, mode: 'live', temps: [{ key: 'pkg', c }], fans: [], power: { card: 60, pkg: null, vram: null, cap: 70 }, gts: [], vram: { total: 16 * 2 ** 30, used: 0, mhz: null, gbps: null }, engines: [], funcs: [], pcie: { rxMbps: null, txMbps: null }, clients: [], hot: on })
ui('warns on every page when a card is too hot', 'settings', async (p, f) => {
  await seen(p.getByText('Cambios hechos'))
  await sleep(300)
  f.send('sample', hot(70, false))
  await sleep(200)
  assert.equal(await p.getByText('pasa de la temperatura de aviso').count(), 0)
  f.send('sample', hot(93.4, true))
  await seen(p.getByRole('alert').getByText('93 °C'))
  f.send('sample', hot(80, false))
  await p.getByText('pasa de la temperatura de aviso').waitFor({ state: 'detached' })
})

const firmware = (edit) => ({ setup: (f) => (f.answers[`GET gpus/${b50}/firmware`] = (w) => (edit(w), w)) })
const lock = (p) => p.locator('button.btn').filter({ hasText: /^\s*(Desbloquear|Bloquear)\s*$/ })
/** What the question mark of a name says. */
const told = async (p, name) => (await p.getByRole('button', { name: `Ayuda: ${name}`, exact: true }).click(), p.locator(':popover-open'))
const cardHelp = (p) => told(p, 'Configuración de la tarjeta')
const figures = (p) => p.locator('dl.profile dd').allInnerTexts()

ui('firmware: a restart is enough for what only needs a restart', 'firmware', async (p) => {
  await seen(p.getByText('Arranque de vídeo (datos), Datos de configuración: basta con reiniciar'))
  assert.equal(await p.getByText('Reiniciar no basta').count(), 0)
}, firmware((w) => (w.restartPending = ['opromdata', 'fwdata'])))

ui('firmware: with both, only the power cut is asked for', 'firmware', async (p) => {
  await seen(p.getByText('Reiniciar no basta'))
  assert.equal(await p.getByText('basta con reiniciar').count(), 0)
}, firmware((w) => ((w.restartPending = ['opromdata']), (w.coldBootPending = ['fwcode']))))

const profile = { version: '203.55', vfs: 24, vfBarMib: 2048, tempMin: 0, tempMax: 0, powerMinW: 0, powerMaxW: 0, buildDate: '', golden: true, exact: false, limitsKnown: false }
ui('firmware: limits that are not known are not called fixed', 'firmware', async (p) => {
  await until(() => figures(p), ['24', '2 GiB', 'Desconocido', 'Desconocido'])
  await seen(p.getByText('No se sabe con certeza qué imagen lleva, ni qué rangos declara'))
  await seen((await cardHelp(p)).getByText('no está en su catálogo, o porque encajan varias que no coinciden'))
}, firmware((w) => (w.profile = profile)))

ui('firmware: an unknown number of partitions is not shown as a number', 'firmware', async (p) => {
  await until(() => figures(p), ['Desconocido', 'Desconocido', 'Ninguno', 'Ninguno'])
  await seen(p.getByText('encaja más de una imagen'))
}, firmware((w) => (w.profile = { ...profile, vfs: -1, vfBarMib: 0, golden: false, limitsKnown: true })))

// Every line of every part: the version and its labels.
const labels = async (p) => Promise.all((await p.locator('.parts article').all()).map(async (a) =>
  Promise.all((await a.locator('.cand').all()).map(async (r) => [await r.locator('.mono').first().innerText(), ...(await r.locator('span:is(.plain, .good, .warn, .accent, .bad)').allInnerTexts())]))))

ui('firmware: every part shows what is installed and what is advised', 'firmware', async (p, f) => {
  await custom(p)
  await until(() => labels(p), [
    [['21.1177', 'Instalada'], ['21.1182', 'Más nueva', 'Recomendada']],
    [['23.1065', 'Instalada'], ['23.1066', 'Más nueva', 'Recomendada']],
    [['23.1065', 'Instalada'], ['23.1066', 'Más nueva', 'Recomendada']],
    [['203.37', 'Golden', 'Instalada', 'Recomendada'], ['203.41', 'Cambia la configuración'], ['203.31', 'Cambia la configuración']],
  ])
  // The installed one is how to leave a part alone.
  const keep = p.getByRole('radio', { name: 'Dejar la 21.1177' }), take = p.getByRole('radio', { name: 'Elegir 21.1182' })
  assert.deepEqual([await keep.isChecked(), await take.isChecked()], [true, false])
  await take.click()
  await seen(p.getByText('1 de 4 piezas elegidas'))
  assert.deepEqual([await keep.isChecked(), await take.isChecked()], [false, true])
  await keep.click()
  await p.getByText('piezas elegidas').waitFor({ state: 'detached' })
  assert.deepEqual([await keep.isChecked(), await take.isChecked()], [true, false])
})

// A card with the public configuration, and the golden one in the library.
const publicOne = (w) => {
  const golden = w.candidates.find((c) => c.image.profile?.golden), other = w.candidates.find((c) => c.image.component === 'fwdata' && c.image.version === '203.41')
  ;[golden.verdict, other.verdict, golden.recommended] = ['sidegrade', 'same', true]
  w.parts.find((v) => v.component === 'fwdata').version = '203.41'
  w.profile = other.image.profile
}
ui('firmware: the golden is advised part by part, but no profile takes it while the lock is on', 'firmware', async (p, f) => {
  f.answers['POST plans'] = () => plan({ kind: 'firmware.flash' })
  await p.locator('.choices input[value=newest]').check()
  await p.getByRole('button', { name: 'Revisar los cambios' }).click()
  await seen(p.getByText('Un plan'))
  const all = (await f.demo(`gpus/${b50}/firmware`)).candidates
  assert.deepEqual(f.asked('POST', 'plans')[0].body.images.map((s) => all.find((c) => c.image.sha256 === s).image.component).sort(), ['fwcode', 'opromcode', 'opromdata'])
  await p.keyboard.press('Escape')
  await custom(p)
  await until(async () => (await labels(p))[3], [['203.41', 'Instalada'], ['203.37', 'Golden', 'Cambia la configuración', 'Recomendada'], ['203.31', 'Cambia la configuración']])
}, firmware(publicOne))

// People look for another golden that unlocks temperature, clock or fan. There is none.
const limits = async (p) => (await p.locator('.parts article').last().locator('summary > .num, .line > .num').allInnerTexts())
ui('firmware: says what the golden brings, and that there is no other', 'firmware', async (p) => {
  await custom(p)
  await until(() => limits(p), ['24 particiones · declara 60–100 °C · 35–84 W', '2 particiones · no declara rangos', '12 particiones · no declara rangos'])
  await seen((await cardHelp(p)).getByText('una sola imagen, y no se conoce otra que desbloquee nada más. El consumo, la frecuencia y el ventilador no dependen de ella.'))
  await p.getByRole('link', { name: 'Ver qué puedes ajustar' }).click()
  await seen(p.getByRole('heading', { name: 'Rendimiento', level: 1 }))
})
ui('firmware: says so too when the golden is only in the library', 'firmware', async (p) => {
  await custom(p)
  await until(async () => (await limits(p))[0], '2 particiones · no declara rangos')
  await seen((await cardHelp(p)).getByText('una sola imagen, y no se conoce otra'))
}, firmware(publicOne))
ui('firmware: says nothing about a golden that is not there', 'firmware', async (p) => {
  await custom(p)
  await until(async () => (await labels(p))[3], [['203.41', 'Instalada'], ['203.31', 'Cambia la configuración']])
  await seen((await cardHelp(p)).getByText('Los rangos son lo que declara el firmware'))
  assert.equal(await p.getByText('una sola imagen').count(), 0)
}, firmware((w) => {
  publicOne(w)
  w.candidates = w.candidates.filter((c) => !c.image.profile?.golden)
}))

ui('firmware: what is installed is shown even if the library lacks it', 'firmware', async (p) => {
  await custom(p)
  await until(async () => (await labels(p)).map((l) => l[0]), [['21.1177', 'Instalada'], ['23.1065', 'Instalada'], ['23.1065', 'Instalada'], ['203.37', 'Golden', 'Instalada', 'Recomendada']])
  assert.equal(await p.getByText('No hay imágenes de esta pieza en la biblioteca').count(), 4)
}, firmware((w) => (w.candidates = [])))

// Images that are not for this card leave the part empty, but there is nothing to download for that.
ui('firmware: an image for another card is not the same as no image', 'firmware', async (p) => {
  await custom(p)
  await seen(p.getByText('no sirven para esta tarjeta'))
  assert.equal(await p.getByText('No hay imágenes de esta pieza en la biblioteca').count(), 0)
}, firmware((w) => {
  for (const c of w.candidates) if (c.image.component === 'fwcode') c.verdict = 'incompatible'
}))

ui('firmware: the installed one is not advised when a newer one can be downloaded', 'firmware', async (p) => {
  await custom(p)
  await until(async () => (await labels(p))[0], [['21.1177', 'Instalada']])
}, firmware((w) => {
  const c = w.candidates.find((c) => c.image.component === 'fwcode')
  Object.assign(c, { verdict: 'same', recommended: false, newest: false, image: { ...c.image, version: '21.1177' } })
}))

ui('firmware: an unknown image with 24 partitions is neither golden nor advised', 'firmware', async (p) => {
  await custom(p)
  await until(async () => (await labels(p))[3], [['203.41', 'Instalada'], ['203.37', 'Cambia la configuración'], ['203.31', 'Cambia la configuración']])
}, firmware((w) => {
  publicOne(w)
  w.candidates.find((c) => c.image.profile?.golden).image.known = false
}))

// Two images may share the version: a screen reader must tell which one is which.
ui('firmware: what tells two configurations apart is in their names', 'firmware', async (p) => {
  await custom(p)
  await seen(p.getByRole('radio', { name: 'Dejar la 203.41, 2 particiones' }))
  await seen(p.getByRole('radio', { name: 'Elegir 203.37, Golden, 24 particiones' }))
  await p.locator('details.lib summary').click()
  await seen(p.getByRole('button', { name: 'Borrar FWDATA 203.37, Golden, 24 particiones' }))
}, firmware(publicOne))

ui('machines are called by their names, not by a number', 'partitions', async (p, f) => {
  await seen(p.getByText('win11-desktop').first())
  assert.equal(await p.getByText(/\b10[1-3]\b/).count(), 0)
  await p.goto(`${f.url}/#/overview`)
  await seen(p.getByText('win11-desktop').first())
  assert.equal(await p.getByText(/\b1(0[1-3]|10)\b/).count(), 0)
})

// The card is reserved for a VM: the versions are the remembered ones, and the server judged without them.
const remembered = (w) => {
  w.available = false
  w.parts = ['fwcode', 'opromcode', 'opromdata', 'fwdata'].map((component) => ({ component, version: w.candidates.find((c) => c.image.component === component && c.verdict !== 'incompatible').image.version, raw: '' }))
  for (const c of w.candidates) if (c.verdict !== 'incompatible') (c.verdict = 'upgrade'), (c.recommended = c.image.component !== 'fwdata')
  for (const x of w.presets) for (const y of x.parts) y.status = 'same'
}
ui('firmware: what is installed is not offered as newer', 'firmware', async (p, f) => {
  const { parts } = await p.evaluate((b) => fetch(`/api/gpus/${b}/firmware`).then((r) => r.json()), b50)
  const now = ['fwcode', 'opromcode', 'opromdata', 'fwdata'].map((c) => parts.find((v) => v.component === c).version)
  await custom(p)
  await until(async () => (await labels(p)).map(([first]) => first), now.map((v, i) => [v, 'Instalada', ...(i < 3 ? ['Recomendada'] : [])])) // the golden is another one
  assert.equal(await p.getByRole('button', { name: /Actualizar/ }).count(), 0)
  await p.goto(`${f.url}/#/overview`)
  await seen(panel(p).getByText('Ver el firmware'))
  assert.equal(await panel(p).getByText('no quita').count(), 0)
}, firmware(remembered))

ui('firmware: a card that answers may have a newer build of the same option ROM', 'firmware', async (p) => {
  await custom(p)
  await seen(p.locator('article').filter({ hasText: 'OPROM code' }).locator('summary').filter({ hasText: 'Más nueva' }))
}, firmware((w) => {
  const c = w.candidates.find((c) => c.image.component === 'opromcode')
  c.verdict = 'upgrade'
  w.parts.find((v) => v.component === 'opromcode').version = c.image.version
}))

const survive = (f) => (f.state = Object.assign(structuredClone(f.state), { gpus: f.state.gpus.map((g, i) => (i ? g : { ...g, survivability: 'Boot' })) }))
ui('firmware: in rescue mode the main firmware goes first and alone, and the lock is at hand', 'firmware', async (p, f) => {
  await seen(p.getByText('La tarjeta no dice qué versiones lleva'))
  assert.equal(await p.locator('.parts article').count(), 4)
  await lock(p).click()
  await until(() => f.asked('POST', `gpus/${b50}/firmware/protect`).map((q) => q.body), [{ protected: false }])
  await p.getByRole('button', { name: 'Leer otra vez' }).click()
  f.answers['POST plans'] = () => plan({ kind: 'firmware.flash' })
  await p.getByRole('button', { name: 'Escribir el firmware principal' }).click()
  await seen(p.getByText('Un plan'))
  const all = (await f.demo(`gpus/${b50}/firmware`)).candidates
  const sent = f.asked('POST', 'plans')[0].body.images
  assert.deepEqual(sent.map((s) => all.find((c) => c.image.sha256 === s).image.component), ['fwcode'])
}, { setup: (f) => (survive(f), firmware((w) => ((w.presets = []), (w.parts = []), (w.profile = null))).setup(f)) })

ui('firmware: in rescue mode the golden is not advised to a card that lacks it', 'firmware', async (p) => {
  await until(async () => (await labels(p))[3].find(([v]) => v === '203.37'), ['203.37', 'Golden', 'Cambia la configuración'])
}, { setup: (f) => (survive(f), firmware((w) => (publicOne(w), (w.presets = []))).setup(f)) })

ui('firmware: in rescue mode it says that the same version cannot be written again', 'firmware', async (p) => {
  await seen(p.getByText('igsc no la escribe otra vez'))
}, { setup: (f) => (survive(f), firmware((w) => (w.presets = [])).setup(f)) })

const stale = [{ bdf: '0000:05:00.0', ids: '8086:e212/8086:1114', mode: 'vfio' }]
ui('boot: old reservations can be removed, even without the card', 'boot', async (p, f) => {
  await seen(p.getByText('0000:05:00.0'))
  f.answers['POST plans'] = () => plan({ kind: 'boot.cleanup', gpu: undefined })
  await p.getByRole('button', { name: 'Quitar las reservas antiguas' }).click()
  await seen(p.getByText('Un plan'))
  assert.deepEqual(f.asked('POST', 'plans')[0].body, { kind: 'boot.cleanup' })
}, { setup: (f) => ((f.state.boot.stale = stale), (f.state.gpus = []), (f.state.boot.cards = [])) })

const session = (o) => ({ setup: (f) => (f.answers['GET session'] = () => ({ authenticated: true, readOnly: false, simulated: false, version: 't', apiToken: 'x', ...o })) })
const mark = async (p) => (await seen(p.locator('.brand')), p.locator('.top').getByText('Solo lectura'))
ui('read-only is always in sight', 'monitor', async (p) => seen(await mark(p)), session({ simulated: true, readOnly: true }))
ui('read-only is always in sight on a phone', 'monitor', async (p) => {
  const m = await mark(p)
  await seen(m)
  await p.mouse.wheel(0, 3000)
  await sleep(300)
  const at = await m.boundingBox()
  assert.ok(at.y >= 0 && at.y < 60 && at.x + at.width <= 390)
}, { ...session({ simulated: true, readOnly: true }), viewport: { width: 390, height: 800 } })
ui('without read-only there is no mark', 'monitor', async (p) => assert.equal(await (await mark(p)).count(), 0))

const token = (p) => p.evaluate(() => localStorage.getItem('token'))
ui('the token of the login goes with every change', 'overview', async (p, f) => {
  // A session cookie without its token cannot act: log in again.
  f.answers['POST login'] = (_, q) => (q.password === 'buena' ? { token: 'T1' } : new Reply(401, { error: x('La contraseña no es correcta.') }))
  await p.getByText('¿Dónde está la primera contraseña?').click()
  await seen(p.getByText('journalctl -u cefiro-gpu-manager')) // it does not always run in a container
  await p.getByLabel('Contraseña').fill('mala')
  await p.getByRole('button', { name: 'Entrar' }).click()
  await seen(p.getByText('La contraseña no es correcta.'))
  await p.getByLabel('Contraseña').fill('buena')
  await p.getByRole('button', { name: 'Entrar' }).click()
  await seen(p.getByRole('navigation'))
  assert.equal(await token(p), 'T1')

  await p.goto(`${f.url}/#/partitions`)
  f.answers['POST plans'] = () => plan({ kind: 'sriov.apply' })
  await review(p).click()
  await p.getByRole('button', { name: 'Cancelar' }).click()
  assert.equal(f.asked('POST', 'plans')[0].token, 'T1')
  assert.equal(f.asked('GET', 'state')[0].token, undefined)
  await p.reload()
  await seen(review(p))

  // The server no longer accepts it.
  f.answers['POST plans'] = () => new Reply(401, { error: x('Entra otra vez.') })
  await review(p).click()
  await seen(p.getByRole('button', { name: 'Entrar' }))
  assert.equal(await token(p), null)
}, { ...session({}), login: true })

ui('a job that fails while the session is closed is told after logging in', 'partitions', async (p, f) => {
  const enter = async () => {
    await p.getByLabel('Contraseña').fill('buena')
    await p.getByRole('button', { name: 'Entrar' }).click()
  }
  f.answers['POST login'] = () => ({ token: 'T3' })
  f.answers['GET jobs'] = () => [job(split)]
  await enter()
  await background(p)
  f.answers['POST plans'] = () => new Reply(401, { error: x('Entra otra vez.') })
  await review(p).click()
  await seen(p.getByRole('button', { name: 'Entrar' }))
  f.answers['GET jobs'] = () => [done({ ...split, status: 'failed', error: x('el kernel no ha podido') })]
  await enter()
  await seen(dialog(p).getByText('el kernel no ha podido'))
}, { ...session({}), login: true })

ui('logging out forgets the token', 'settings', async (p, f) => {
  f.answers['POST login'] = () => ({ token: 'T2' })
  await p.getByLabel('Contraseña').fill('buena')
  await p.getByRole('button', { name: 'Entrar' }).click()
  await p.getByRole('button', { name: 'Cerrar sesión' }).click()
  await seen(p.getByRole('button', { name: 'Entrar' }))
  assert.equal(f.asked('POST', 'logout')[0].token, 'T2')
  assert.equal(await token(p), null)
}, { ...session({}), login: true })

const focused = (p) => p.evaluate(() => document.activeElement?.textContent.trim())
ui('closing a plan gives the focus back to what opened it', 'partitions', async (p, f) => {
  f.answers['POST plans'] = (_, q) => plan({ kind: q.kind, notices: [{ code: 'x', level: 'block', title: x('Hay VF en uso'), body: x(''), fix: x('') }] })
  await review(p).focus()
  await p.keyboard.press('Enter')
  await seen(p.locator('dialog'))
  await p.keyboard.press('Escape')
  await until(() => focused(p), 'Guardar este reparto')
})
ui('closing a job gives the focus back to what opened it', 'settings', async (p) => {
  await p.locator('button.link').first().focus()
  await p.keyboard.press('Enter')
  await seen(p.locator('dialog'))
  await p.keyboard.press('Escape')
  await until(() => focused(p), 'Un cambio')
}, { setup: (f) => (f.answers['GET audit'] = () => [done({ id: 'old', log: [{ time: '', step: 0, kind: 'out', text: 'ok' }] })]) })

ui('overview: the golden is shown even if its version cannot be read', 'overview', async (p) => {
  await until(() => panel(p).getByText('Golden').count(), 1)
}, firmware((w) => ((w.available = false), (w.parts = []))))

ui('overview: partitions of unknown size are not measured with a ruler', 'overview', async (p, f) => {
  const card = panel(p)
  await seen(card.locator('.ruler'))
  f.change((s) => s.gpus[0].vfs.forEach((v) => (v.vram = -1)))
  await card.locator('.ruler').waitFor({ state: 'detached' })
  assert.equal(await card.getByText('tan ancho como su memoria').count(), 0)
})

ui('monitor: the partition in front stays there with another period', 'monitor', async (p) => {
  const one = p.locator('figure').first().getByRole('button', { name: /jellyfin/ })
  await one.click()
  await p.getByRole('button', { name: '1 h' }).click()
  await sleep(500)
  assert.equal(await one.getAttribute('aria-pressed'), 'true')
})

ui('a warning does not look like something that only informs', 'boot', async (p) => {
  await until(() => p.evaluate(() => {
    const of = (level) => {
      const e = document.querySelector('.notice.warn').cloneNode()
      e.className = e.className.replace('warn', level)
      document.querySelector('main').append(e)
      return getComputedStyle(e).backgroundColor
    }
    return new Set(['info', 'warn', 'danger'].map(of)).size
  }), 3)
})

ui('monitor: a period that cannot be read does not keep the charts of the one before', 'monitor', async (p, f) => {
  await seen(p.locator('main figure svg'))
  f.answers[`GET gpus/${b50}/history`] = () => new Reply(500, { error: x('No se pudo leer el historial') })
  await p.getByRole('button', { name: '6 h' }).click()
  await seen(p.getByText('No se pudo leer el historial'))
  await until(() => p.locator('main figure').count(), 0)
  delete f.answers[`GET gpus/${b50}/history`]
  await p.getByRole('button', { name: '5 min', exact: true }).click()
  await seen(p.locator('main figure svg'))
})

ui('closing the window of a running change gives the focus back to its bar', 'overview', async (p, f) => {
  f.send('job', job({ id: 'J2', kind: 'sriov.apply', gpu: b50, title: x('Repartir') }))
  await p.locator('.running').focus()
  await p.keyboard.press('Enter')
  await seen(p.locator('dialog'))
  await p.keyboard.press('Escape')
  await until(() => p.evaluate(() => document.activeElement?.classList.contains('running')), true)
})

ui('partitions: what is being typed does not move when the split no longer fits', 'partitions', async (p) => {
  const memory = p.getByLabel('Memoria de la partición 1')
  const top = () => memory.evaluate((e) => Math.round(e.getBoundingClientRect().top + scrollY))
  const before = await top()
  await memory.fill('12000')
  await seen(p.getByText('Te pasas en'))
  assert.equal(await top(), before)
  assert.equal(await p.locator('.ruler b').count(), 0)
})

const phone = { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true }
/** More cards like the first one, each at an address of its own. */
const cards = (n) => (f) => {
  const g = f.state.gpus[0]
  f.state.gpus = Array.from({ length: n }, (_, i) => (i ? { ...structuredClone(g), bdf: `0000:${40 + i}:00.0` } : g))
}
/** What a person would touch in the middle of an element is that element. */
const uncovered = (l) => l.evaluate((e) => {
  const r = e.getBoundingClientRect()
  return [r.top + 2, r.bottom - 2].every((y) => e.contains(document.elementFromPoint(r.left + r.width / 2, y)) )
})

/** Playwright's own click moves the page to reach what stays on screen. A person's does not. */
const tap = async (p, l) => {
  const b = await l.boundingBox()
  await p.mouse.click(b.x + b.width / 2, b.y + b.height / 2)
}

ui('phone: nothing covers the open menu, and what is under it cannot be reached', 'partitions', async (p) => {
  const burger = p.getByRole('button', { name: 'Menú' })
  const open = () => burger.getAttribute('aria-expanded')
  await seen(p.locator('main h1'))
  await burger.click()
  await seen(p.locator('aside nav'))
  for (const l of [p.locator('aside .section-tag').first(), p.locator('aside a').first()]) assert.equal(await uncovered(l), true)
  await p.locator('aside a').last().focus()
  await p.keyboard.press('Tab')
  assert.equal(await p.evaluate(() => !!document.activeElement?.closest('main')), false)
  await p.locator('aside a').last().focus()
  await p.keyboard.press('Escape')
  assert.equal(await open(), 'false')
  assert.equal(await burger.evaluate((e) => e === document.activeElement), true)
  // The page that is already open closes it too, and stays where it was.
  await p.evaluate(() => scrollTo(0, 700))
  await tap(p, burger)
  await tap(p, p.locator('aside a[aria-current]'))
  await until(open, 'false')
  assert.equal(await p.evaluate(() => scrollY), 700)
  // A key held on a link does not go on to the button that takes the focus.
  await burger.click()
  await p.locator('aside a[href="#/boot"]').focus()
  for (let i = 0; i < 2; i++) {
    await p.keyboard.down('Enter')
    await sleep(100)
  }
  await p.keyboard.up('Enter')
  assert.equal(await open(), 'false')
  // And a page that grows with the menu open is not left dead.
  await burger.click()
  await p.setViewportSize({ width: 1180, height: 800 })
  await until(() => p.locator('main').evaluate((e) => e.inert), false)
}, { ...phone, setup: cards(2) })

ui('phone: with several cards, the chosen one is in sight', 'boot', async (p) => {
  const chosen = p.locator('.cards [aria-pressed="true"]')
  const inside = () => chosen.evaluate((e) => {
    const [a, b] = [e.getBoundingClientRect(), e.parentElement.getBoundingClientRect()]
    return a.left >= b.left - 1 && a.right <= b.right + 1
  })
  await p.goto(p.url().replace('#/boot', '#/overview'))
  await panel(p, 3).locator('a[href="#/boot"]').click()
  await seen(chosen)
  assert.match(await chosen.innerText(), /43:00\.0/)
  await until(inside, true)
  await p.reload()
  await seen(chosen)
  await until(inside, true)
}, { ...phone, setup: cards(4) })

/** The answer to a button at the foot of a long page. */
const refused = async (p, f) => {
  f.answers['POST plans'] = () => new Reply(409, { error: x('Ahora no se puede') })
  await p.getByLabel('Memoria de la partición 1').fill('2048')
  await p.locator('.foot .btn.primary').last().click()
  const notice = p.locator('.notice', { hasText: 'Ahora no se puede' })
  await seen(notice)
  assert.equal(await uncovered(notice), true)
}
ui('what goes wrong is said in sight of the button that was pressed', 'partitions', refused, { setup: cards(2) })
ui('phone: what goes wrong is said in sight of the button that was pressed', 'partitions', refused, { ...phone, setup: cards(2) })

ui('a notice that stays in sight does not cover what takes the focus', 'partitions', async (p, f) => {
  for (const viewport of [{ width: 1280, height: 700 }, { width: 390, height: 844 }, { width: 320, height: 256 }]) {
    await p.setViewportSize(viewport)
    await refused(p, f)
    await p.locator('main a, main button').last().focus()
    for (let i = 0; i < 20; i++) {
      await p.keyboard.press('Shift+Tab')
      const hidden = await p.evaluate(() => {
        const e = document.activeElement
        if (!e?.closest('main') || e.closest('.now')) return ''
        const [a, b] = [e.getBoundingClientRect(), document.querySelector('.now').getBoundingClientRect()]
        return a.top >= b.top && a.bottom <= b.bottom ? e.outerHTML.slice(0, 80) : ''
      })
      assert.equal(hidden, '', `at ${viewport.width}`)
    }
    await p.getByRole('button', { name: 'Entendido' }).click()
  }
}, { setup: cards(2) })

ui('boot: the filled button is the one of what was chosen', 'boot', async (p, f) => {
  const filled = p.locator('main .btn.primary')
  await until(() => filled.allInnerTexts(), ['Revisar y aplicar'])
  await byHand(p)
  await p.locator('.params input:not(:disabled)').first().click()
  await until(() => filled.allInnerTexts(), ['Revisar y aplicar las opciones'])
  await p.locator('input[name="mode"]:not(:checked)').last().click()
  await until(() => filled.allInnerTexts(), ['Revisar y aplicar'])
}, { setup: (f) => f.state.boot.cards.forEach((c) => (c.now = c.next = 'sriov')) })

ui('overview: a version is never broken in pieces, next to the menu or without it', 'overview', async (p) => {
  const version = p.locator('.facts').getByText(/^Versión \d/)
  await seen(version)
  for (const width of [360, 640, 768, 780, 861, 900, 960, 1024, 1045, 1100, 1280]) {
    await p.setViewportSize({ width, height: 900 })
    for (const v of await version.all()) assert.ok((await v.boundingBox()).height < 30, `${await v.innerText()} at ${width}`)
  }
})

ui('the title of a page and its buttons do not overlap at any width', 'doctor', async (p) => {
  await seen(p.locator('main h1'))
  for (const width of [360, 640, 760, 861, 880, 900, 1024, 1056, 1060, 1100, 1240, 1360]) {
    await p.setViewportSize({ width, height: 900 })
    const over = await p.evaluate(() => {
      const range = document.createRange()
      range.selectNodeContents(document.querySelector('main h1'))
      const [a, b] = [range.getBoundingClientRect(), document.querySelector('main .actions').getBoundingClientRect()]
      return a.right > b.left && b.right > a.left && a.bottom > b.top && b.bottom > a.top
    })
    assert.equal(over, false, `at ${width}`)
  }
})

ui('diagnostics: only what has something to show can be opened', 'doctor', async (p, f) => {
  await seen(p.locator('main .rows li'))
  await p.locator('main details').evaluateAll((l) => l.forEach((e) => (e.open = true)))
  assert.equal(await p.locator('main details').evaluateAll((l) => l.filter((e) => !e.querySelector('.inner, pre')?.innerText.trim()).length), 0)
  assert.ok((await p.locator('main .line').count()) > 0)
  // What fails or needs a look says in sight what it costs and what to do.
  for (const row of await p.locator('section:is(.fail, .warn) .rows > li').all()) {
    assert.ok((await row.locator('.inner > p').first().innerText()).trim())
    assert.match(await row.innerText(), /Qué hacer:/)
  }
})

ui('diagnostics: what is not usual is told whole, with the lines it speaks of', 'doctor', async (p, f) => {
  f.answers['GET doctor'] = () => [
    { id: 'driver.bound', area: 'driver', status: 'fail', title: x('Nadie lleva la tarjeta'), detail: x('Nada puede usarla'), fix: x('Quita el ajuste que se ve abajo'), evidence: '/etc/modprobe.d/x.conf: blacklist xe' },
    { id: 'platform.iommu', area: 'platform', status: 'warn', title: x('La IOMMU está desactivada'), detail: x('No se puede dar a una VM'), fix: x('Actívala en la BIOS') },
  ]
  await p.getByRole('button', { name: 'Comprobar otra vez' }).click()
  for (const text of ['Nada puede usarla', 'blacklist xe', 'No se puede dar a una VM', 'Actívala en la BIOS']) await seen(p.getByText(text))
})

ui('a plan tells in sight all that is not mere background', 'firmware', async (p, f) => {
  const note = (code, body) => ({ code, level: 'info', title: x(`Aviso ${code}`), body: x(body), fix: nothing })
  f.answers['POST plans'] = () => plan({ kind: 'firmware.flash', notices: [note('untested', 'Nadie cuenta haberlo hecho'), note('two-goes', 'Primero una y luego la otra'), note('something-new', 'Esto acaba de llegar'), note('fwdata-kept', 'No se escribe')] })
  await custom(p, true)
  await p.getByRole('button', { name: 'Revisar qué cambiaría' }).click()
  for (const text of ['Nadie cuenta haberlo hecho', 'Primero una y luego la otra', 'Esto acaba de llegar']) await seen(p.getByText(text))
  const aside = p.getByText('No se escribe')
  assert.equal(await aside.isVisible(), false)
  await p.getByRole('button', { name: 'Ayuda: Aviso fwdata-kept' }).click()
  await seen(aside)
})

ui('partitions: an example says in sight what to know before choosing it', 'partitions', async (p) => {
  await p.locator('summary').filter({ hasText: 'Repartos de ejemplo' }).click()
  await seen(p.locator('.split').filter({ hasText: 'Toda la GPU para una VM' }).getByText('Sin las salidas de vídeo de la tarjeta', { exact: true }))
  await seen(p.locator('.split').filter({ hasText: 'Un escritorio y un servicio' }).getByText('Si el servicio va en un contenedor, cámbialo en «Para usarla en»', { exact: true }))
})

ui('boot: on a phone the options go one under another', 'boot', async (p) => {
  await p.setViewportSize({ width: 360, height: 800 })
  await seen(p.locator('.choices .choice'))
  assert.equal(new Set(await p.locator('.choices .choice').evaluateAll((l) => l.map((e) => Math.round(e.getBoundingClientRect().left)))).size, 1)
  assert.equal(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true)
})

ui('firmware: one filled button at a time', 'firmware', async (p) => {
  const filled = p.locator('main .btn.primary')
  await seen(filled)
  assert.equal(await filled.count(), 1)
  await custom(p, true)
  await seen(p.getByRole('button', { name: 'Revisar qué cambiaría' }))
  assert.equal(await filled.count(), 1)
})

ui('firmware: a profile says what it does to every part, and each can be changed by hand', 'firmware', async (p, f) => {
  await until(() => p.locator('.choices input[value=flexible]').isChecked(), true)
  await seen(p.locator('.does li').filter({ hasText: 'FWDATA' }).getByText('Ya la tienes'))
  // From the profile to the parts, with nothing lost on the way.
  await custom(p, true)
  await seen(p.getByText('3 de 4 piezas elegidas'))
  await p.getByRole('radio', { name: 'Dejar la 21.1177' }).click()
  await seen(p.getByText('2 de 4 piezas elegidas'))
  f.answers['POST plans'] = () => plan({ kind: 'firmware.flash' })
  await p.getByRole('button', { name: 'Revisar qué cambiaría' }).click()
  await seen(p.getByText('Un plan'))
  assert.equal(f.asked('POST', 'plans')[0].body.images.length, 2)
})

ui('firmware: a profile that would change the configuration says that it is locked', 'firmware', async (p, f) => {
  const newest = p.locator('.choices .choice').filter({ has: p.locator('input[value=newest]') })
  await seen(newest.getByText('Bloqueada: se queda la tuya (24 particiones)'))
  await newest.locator('input').check()
  await seen(p.getByText('Bloqueada: se queda como está'))
  await p.getByRole('button', { name: 'Desbloquear la configuración' }).click()
  await until(() => f.asked('POST', `gpus/${b50}/firmware/protect`).map((q) => q.body), [{ protected: false }])
})

const b60 = '0000:43:00.0'
ui('boot: a card without a split waits until one is chosen', 'boot', async (p, f) => {
  await p.locator('.cards [aria-pressed]').filter({ hasText: 'B60' }).click()
  await p.locator('.choices input[value=sriov]').check()
  await until(() => p.locator('.splits label').count(), 4)
  await p.getByRole('button', { name: /Ver otros \d repartos/ }).click()
  assert.ok((await p.locator('.splits label').count()) > 6)
  const go = p.getByRole('button', { name: 'Revisar y aplicar' })
  await until(() => go.isDisabled(), true)
  await p.locator('.splits input[value=equal-2]').check()
  f.answers['POST plans'] = (_, q) => plan({ kind: q.kind })
  await go.click()
  await seen(p.getByText('Un plan'))
  assert.deepEqual(f.asked('POST', 'plans')[0].body, { kind: 'boot.mode', gpu: b60, mode: 'sriov', preset: 'equal-2' })
})

ui('overview: every warning goes to where it is solved, with its card', 'overview', async (p) => {
  const first = p.locator('main section').first()
  await seen(first.getByRole('heading', { name: 'Conviene revisar' }))
  assert.equal(await p.locator('main .lead').count(), 0)
  await first.getByRole('link', { name: /Arrancar la VM win11-games/ }).click()
  await seen(p.getByRole('heading', { name: 'Arranque', level: 1 }))
  assert.match(await p.locator('.cards [aria-pressed=true]').innerText(), /B60/)
})

ui('partitions: says who would be left without one, and that a split ends with the power', 'partitions', async (p, f) => {
  await p.getByLabel('Quitar una').click()
  await seen(p.getByText('Con este reparto, ollama se queda sin partición y no arrancará'))
  await p.getByLabel('Quitar una').click()
  await seen(p.getByText('Con este reparto, jellyfin y ollama se quedan sin partición y no arrancarán'))
  const again = p.getByRole('button', { name: 'Repetirlo en cada arranque' })
  assert.equal(await again.isDisabled(), true)
  await discard(p).click()
  assert.equal(await p.getByText('no arrancará').count(), 0)
  f.answers['POST plans'] = (_, q) => plan({ kind: q.kind })
  await again.click()
  await seen(p.getByText('Un plan'))
  assert.deepEqual(f.asked('POST', 'plans')[0].body, { kind: 'boot.mode', gpu: b50, mode: 'sriov' })
})

/** A split chosen for the next boot, with some number of partitions now. */
const waiting = (now) => ({ setup: (f) => {
  f.state = structuredClone(f.state)
  const [g] = f.state.gpus
  const [card] = f.state.boot.cards
  g.vfs.length = g.numVfs = now
  const vf = { vramMib: 15616, quantumMs: 16, timeoutUs: 16000, driver: 'vfio-pci', label: '' }
  Object.assign(g.sriov, { staged: true, drift: [], desired: { vfs: [vf], hostQuantumMs: 16, hostTimeoutUs: 16000 } })
  Object.assign(card, { now: now ? 'sriov' : 'xe', next: 'sriov' })
} })
ui('partitions: a split that waits for the reboot is not a problem', 'partitions', async (p) => {
  await seen(p.locator('.notice.info').getByText('Al reiniciar habrá otro reparto, de 1 partición'))
  assert.equal(await p.getByText('El reparto actual no es el que guardaste').count(), 0)
  assert.equal(await count(p), '3')
  await p.goto(p.url().replace('partitions', 'boot'))
  await seen(p.locator('.notice.info').getByText('El reparto nuevo se creará al reiniciar'))
  await until(() => p.locator('.does .parts > span').allTextContents(), ['win11-desktop 15,2 GiB'])
}, waiting(3))
ui('partitions: with none yet, the split that waits can be created now', 'partitions', async (p) => {
  await seen(p.getByText('Este reparto se creará al reiniciar'))
  assert.equal(await count(p), '1')
  assert.equal(await review(p).isEnabled(), true)
}, waiting(0))
ui('boot: a start that could not create the partitions does not ask for another', 'boot', async (p) => {
  await seen(p.getByText('En el último arranque no se pudieron crear las particiones'))
  assert.equal(await p.getByText('Hay un cambio esperando al reinicio').count(), 0)
}, { setup: (f) => {
  waiting(0).setup(f)
  f.state.gpus[0].sriov.staged = false
  Object.assign(f.state.boot.service, { installed: true, enabled: true, failed: true })
} })
ui('boot: without an IOMMU it is said where the split is chosen', 'boot', async (p) => {
  await seen(p.locator('.choices .why').getByText('ninguna VM puede recibir una partición'))
}, { setup: (f) => {
  f.state = structuredClone(f.state)
  Object.assign(f.state.boot.cards[0].profiles.find((o) => o.mode === 'sriov'), { needsSplit: true, why: x('La IOMMU está apagada y sin ella ninguna VM puede recibir una partición.'), fix: x('Activa «SVM» e «IOMMU» en la BIOS.') })
} })

ui('partitions: an example is only a start, and names come from the machines there are', 'partitions', async (p) => {
  await p.getByText('Repartos de ejemplo').click()
  await p.locator('.splits input[value=desktop-service]').check()
  await until(() => count(p), '2')
  assert.deepEqual(await p.locator('#machines option').evaluateAll((l) => l.map((o) => o.value)), ['jellyfin', 'ollama', 'win11-desktop', 'win11-games'])
  await p.getByLabel('Nombre de la partición 1').fill('win11-games')
  await until(() => p.locator('#machines option').count(), 3)
})

ui('boot: a profile brings its options, and one plan has them all', 'boot', async (p, f) => {
  await p.locator('input[value=vfio]').check()
  const noats = p.locator('.option').filter({ hasText: 'pci=noats' }).locator('input')
  await until(() => noats.isChecked(), true)
  f.answers['POST plans'] = (_, q) => plan({ kind: q.kind })
  await p.locator('.does').getByRole('button', { name: 'Revisar y aplicar' }).click()
  await seen(p.getByText('Un plan'))
  assert.deepEqual(f.asked('POST', 'plans')[0].body, { kind: 'boot.mode', gpu: b50, mode: 'vfio', params: { 'pci=noats': true } })
  await p.keyboard.press('Escape')
  // With a split there is a single box, which says who should tick it.
  await p.locator('input[value=sriov]').check()
  await until(() => noats.isChecked(), false)
  const option = p.locator('.option').filter({ hasText: 'pci=noats' })
  await seen(option.getByText('Evita que el host se cuelgue al usar la tarjeta en VM'))
  await seen(option.getByText('Márcala solo si el equipo se ha colgado alguna vez'))
  assert.equal(await p.locator('.does').getByRole('button', { name: /^(Sí|No)/ }).count(), 0)
  await noats.check()
  await p.locator('.does').getByRole('button', { name: 'Revisar y aplicar' }).click()
  await until(() => f.asked('POST', 'plans').length, 2)
  assert.deepEqual(f.asked('POST', 'plans')[1].body.params, { 'pci=noats': true })
})

ui('monitor: the log of the system has a tab, and every line can be explained', 'monitor', async (p) => {
  assert.equal(await p.getByText(/tablas/).count(), 0)
  await p.getByRole('link', { name: 'Registros' }).click()
  const pane = p.locator('.pane')
  await seen(pane.getByText('Running in SR-IOV PF mode'))
  const all = await pane.locator('li.line').count()
  await p.getByLabel('Buscar en las líneas').fill('guc')
  await until(async () => (await pane.locator('li.line').count()) < all, true)
  await p.getByLabel('Buscar en las líneas').fill('nada de nada')
  await p.getByRole('button', { name: 'Quitar los filtros' }).click()
  await until(async () => (await pane.locator('li.line').count()) >= all, true)
  await p.reload()
  await seen(p.locator('.pane'))
  assert.match(p.url(), /monitor\/logs$/, 'the tab stays after a reload')
})

ui('diagnostics: what is well is folded, and what is not is open', 'doctor', async (p) => {
  await seen(p.getByText('Qué hacer:').first())
  const passed = p.locator('.passed')
  await seen(passed.getByText('Lo demás está bien'))
  assert.equal(await passed.locator('.rows').isVisible(), false)
  await passed.locator('summary').first().click()
  assert.ok((await passed.locator('li').count()) > 20)
})

const past = (f, edit) => (f.answers[`GET gpus/${b50}/history`] = (h) => (edit(h), h))
const chart = (p, title) => p.locator('figure').filter({ has: p.getByRole('heading', { name: title, exact: true }) })
ui('monitor: the figures are the latest reading whatever the period, and a dash when there is none', 'monitor', async (p, f) => {
  let measured = true
  past(f, (h) => {
    for (const k in h.now) h.now[k] = measured ? h.now[k] ?? 1 : null
    if (measured) Object.assign(h.now, { 'temp.pkg': 71, 'engine.render': 93, 'power.cap': 66 })
  })
  const heat = chart(p, 'Temperaturas'), work = chart(p, 'Uso por motor'), power = chart(p, 'Consumo')
  const figures = async () => [
    await heat.locator('.heads strong').first().innerText(),
    await heat.locator('.legend .value').first().innerText(),
    (await heat.locator('.plot > svg').getAttribute('aria-label')).match(/GPU ([^,]*)/)[1],
    await work.locator('text.value').first().textContent(),
    await power.locator('.chip text').textContent(),
  ]
  const now = ['71 °C', '71 °C', '71 °C', '93 %', 'Límite 66,0 W']
  await until(figures, now)
  await p.getByRole('button', { name: '7 días' }).click()
  await until(async () => (await heat.locator('.tick').allTextContents()).some((s) => /[a-z]{3}/.test(s)), true, 'the days of the week')
  await until(figures, now)
  // It falls asleep: what it did stays drawn, but nothing passes for the present.
  measured = false
  f.send('sample', { t: Date.now(), bdf: b50, mode: 'asleep', temps: [], fans: [], power: { card: null, pkg: null, vram: null, cap: null }, gts: [], vram: { total: 16 * 2 ** 30, used: -1, mhz: null, gbps: null }, engines: [], funcs: [], pcie: { rxMbps: null, txMbps: null }, clients: [] })
  await until(figures, ['–', '–', '–', '0 %', 'Límite']) // asleep it does no work
  assert.deepEqual(await chart(p, 'Uso por partición').locator('.value').allInnerTexts(), ['0 %', '0 %', '0 %', '0 %'])
  assert.ok((await heat.locator('.plot path:not(.area)').last().getAttribute('d')).length > 100)
})

/** Points at reading number i of a chart. */
async function point(figure, i) {
  const svg = figure.locator('.plot > svg')
  await svg.scrollIntoViewIfNeeded()
  const [b, grid] = [await svg.boundingBox(), await svg.locator('rect').first().evaluate((r) => [r.x.baseVal.value, r.width.baseVal.value])]
  const n = await figure.page().evaluate(() => window.points)
  await figure.page().mouse.move(b.x + grid[0] + (i / (n - 1)) * grid[1], b.y + b.height / 2)
}
ui('monitor: smoothing hides no peak and fills no hole', 'monitor', async (p, f) => {
  past(f, (h) => {
    const n = h.series['engine.render'].length
    h.series['engine.render'] = Array.from({ length: n }, (_, i) => (i === 300 ? 100 : 0))
    h.series['temp.pkg'] = Array.from({ length: n }, (_, i) => (i < 200 ? 40 : i < 202 ? null : 70))
    h.series['temp.vram'] = Array(n).fill(50)
  })
  const heat = chart(p, 'Temperaturas'), work = chart(p, 'Uso por motor')
  const size = async (m) => p.evaluate(([b, m]) => fetch(`/api/gpus/${b}/history?minutes=${m}`).then((r) => r.json()).then((h) => (window.points = h.series['temp.pkg'].length)), [b50, m])
  const pieces = async () => (await heat.locator('.plot path:not(.area)').last().getAttribute('d')).split('M').length - 1
  await seen(work)
  await size(15)
  await point(work, 300)
  await seen(work.getByText('0 a 100', { exact: true }))
  // Every reading has its point here, and two that come late are not a hole.
  assert.equal(await pieces(), 1)
  await p.getByRole('button', { name: '7 días' }).click()
  await until(pieces, 2)
  await size(10080)
  await point(heat, 201)
  const gpu = heat.locator('.tip li').filter({ hasText: 'GPU' })
  await until(() => gpu.locator('b').innerText(), '–')
  assert.equal(await gpu.locator('small').count(), 0)
})

ui('settings: only a number that makes sense is saved, and what is not saved does not say so', 'settings', async (p, f) => {
  const box = p.locator('.temp'), save = p.getByRole('button', { name: 'Guardar', exact: true }), saved = p.getByText('Guardado', { exact: true })
  const wrong = p.getByText('Pon un número entero de 0 a 120')
  await until(() => box.inputValue(), '90')
  await box.fill('80')
  await save.click()
  await seen(saved)
  for (const v of ['', '500', '-5', '55.5']) {
    await box.fill(v)
    assert.deepEqual([await saved.count(), await wrong.count()], [0, 0], `typing ${v}`)
    await save.click()
    await seen(wrong)
    assert.equal(await saved.count(), 0, v)
  }
  assert.deepEqual(f.asked('PUT', 'config/settings').map((q) => q.body.alertTempC), [80])
  await box.fill('0')
  await save.click()
  await seen(saved)
  assert.equal(await wrong.count(), 0)
  await p.locator('input[value=always]').check()
  assert.equal(await saved.count(), 0)
  f.answers['PUT config/settings'] = () => new Reply(500, { error: x('No se pudo guardar') })
  await p.locator('input[value=adaptive]').check()
  await save.click()
  await seen(p.getByText('No se pudo guardar'))
  assert.equal(await saved.count(), 0)
}, { setup: (f) => (f.answers['GET config'] = (c) => ((c.settings = { polling: 'adaptive', alertTempC: 90 }), c)) })

ui('partitions: an empty box is not a zero', 'partitions', async (p) => {
  const memory = p.getByLabel('Memoria de la partición 2'), strip = p.getByLabel('Memoria de cada partición')
  const drawn = () => strip.innerText()
  await memory.fill('1024')
  await until(async () => /1 GiB/.test(await drawn()), true)
  const before = await drawn()
  await memory.fill('')
  assert.equal(await drawn(), before)
  await memory.blur()
  assert.equal(await memory.inputValue(), '1024')
  await p.locator('.count').fill('')
  await p.locator('.count').blur()
  assert.equal(await count(p), '3')
  await p.locator('.count').fill('99')
  await p.locator('.count').blur()
  assert.equal(await count(p), '24')
})

ui('partitions: says what has to be off for each change, and what fails with too much memory', 'partitions', async (p) => {
  await seen(p.getByText('En marcha: win11-desktop, jellyfin y ollama. Apágalas para cambiar memoria, uso o cantidad.'))
  await p.getByLabel('Añadir una').click() // with four, each window is 8 GiB
  await p.getByLabel('Memoria de la partición 1').fill('9000')
  await seen(p.getByText('fallan algunos programas de Linux (vídeo por hardware, OpenVINO, Mesa). Con Windows no hay datos.'))
})

ui('overview: a card with the xe driver and no partitions says why', 'overview', async (p) => {
  await seen(panel(p).getByText('Hace falta Linux 6.17 o posterior'))
  assert.equal(await panel(p).getByText('Sin driver xe').count(), 0)
}, { setup: (f) => {
  const g = f.state.gpus[0]
  Object.assign(g, { totalVfs: 0, numVfs: 0, vfs: [] })
  Object.assign(g.sriov, { supported: false, reason: x('La tarjeta admite 24 particiones, pero el driver no ofrece ninguna. Hace falta Linux 6.17 o posterior.') })
} })

ui('firmware: unlocking the configuration does not choose another one', 'firmware', async (p, f) => {
  let locked = true
  f.answers[`GET gpus/${b50}/firmware`] = (w) => ({ ...w, protected: locked })
  f.answers[`POST gpus/${b50}/firmware/protect`] = (_, q) => ((locked = q.protected), new Reply(204))
  const mine = p.getByRole('radio', { name: 'Dejar la 203.37, Golden, 24 particiones' })
  const choose = (v) => p.locator(`.choices input[value=${v}]`).check()
  await choose('newest')
  await custom(p, true)
  await seen(p.getByText('3 de 4 piezas elegidas'))
  await p.locator('.parts').getByRole('button', { name: 'Desbloquear', exact: true }).click()
  await seen(p.getByText('Ya se puede elegir otra en «A medida»'))
  assert.equal(await mine.isChecked(), true)
  await seen(p.getByText('3 de 4 piezas elegidas'))
  // Unlocked, the profile does bring it, and another profile takes it away again.
  await choose('newest')
  await custom(p, true)
  await seen(p.getByText('4 de 4 piezas elegidas'))
  await choose('flexible')
  await custom(p, true)
  await seen(p.getByText('3 de 4 piezas elegidas'))
  assert.equal(await mine.isChecked(), true)
  // Nor does it come back with the lock off, once the lock has taken it away.
  await choose('newest')
  await custom(p, true)
  await seen(p.getByText('4 de 4 piezas elegidas'))
  await lock(p).click()
  await seen(p.getByText('3 de 4 piezas elegidas'))
  await lock(p).click()
  await seen(p.getByText('Ya se puede elegir otra en «A medida»'))
  await seen(p.getByText('3 de 4 piezas elegidas'))
  assert.equal(await mine.isChecked(), true)
})

ui('firmware: without profiles the way to the downloads is in sight, and nobody says that nothing is missing', 'firmware', async (p) => {
  await seen(p.getByText('En la biblioteca no hay ninguna imagen para esta tarjeta'))
  assert.equal(await p.locator('.parts').getByRole('link', { name: 'Ir a Descargas' }).count(), 4)
  assert.deepEqual(await p.locator('main .btn.primary').allInnerTexts(), ['Descargas'])
  assert.equal(await p.getByText('Ya la tienes').count(), 0)
  await p.locator('main').getByRole('link', { name: 'Descargas', exact: true }).click()
  await seen(p.getByRole('heading', { name: 'Descargas', level: 1 }))
  await p.getByText('Todos los paquetes de firmware').click()
  await seen(p.locator('main details').getByRole('button', { name: 'Descargar' }))
}, { setup: (f) => {
  survive(f)
  firmware((w) => ((w.presets = []), (w.candidates = []))).setup(f)
  f.answers['GET firmware/sources'] = (l) => l.map((s) => ({ ...s, have: false }))
} })
ui('firmware: with everything the profiles ask for, the downloads are out of the way', 'firmware', async (p) => {
  await seen(p.getByRole('button', { name: 'Revisar los cambios' }))
  await seen(p.locator('main a.btn:not(.primary)').getByText('Descargas'))
  for (const no of ['Descargar lo que falta', 'En la biblioteca no hay ninguna imagen']) assert.equal(await p.getByText(no).count(), 0, no)
  await p.locator('main').getByRole('link', { name: 'Descargas', exact: true }).click()
  await seen(p.getByText('Todos los paquetes de firmware'))
  assert.equal(await p.locator('main details').first().evaluate((e) => e.open), false)
})
ui('firmware: an image newer than Cefiro says so, and what that means', 'firmware', async (p) => {
  await custom(p)
  const part = p.locator('.parts article').first()
  await seen(part.getByText('Posterior a Cefiro', { exact: true }))
  await seen((await told(p, 'Firmware principal')).getByText('no las recomienda hasta que lleven al menos tres meses publicadas'))
  await p.keyboard.press('Escape')
  await p.locator('details.lib summary').click()
  assert.equal(await p.locator('tr').getByText('Posterior a Cefiro', { exact: true }).count(), 1)
  await seen((await told(p, 'FW code 21.1182')).getByText('LVFS o Intel'))
}, { setup: (f) => {
  firmware((w) => (w.candidates.find((c) => c.image.version === '21.1182').image.late = true)).setup(f)
  f.answers['GET firmware/images'] = (l) => l.map((i) => ({ ...i, late: i.version === '21.1182' }))
} })
ui('firmware: what is lost is explained in sight', 'firmware', async (p) => {
  await p.locator('.choices input[value=newest]').check()
  await seen(p.locator('.does').getByText('Solo podrás tener 2 a la vez'))
}, firmware((w) => (w.protected = false)))

const fwupd = (rare) => firmware((w) => Object.assign(w, { rare, fwupd: { installed: true, version: '2.0', blocked: false } }))
ui('firmware: warns about fwupd when there is something to lose', 'firmware', async (p) => {
  await seen(p.locator('.notice.danger').getByText('bastaría para perder esta configuración'))
}, fwupd(true))
ui('firmware: without anything to lose, fwupd is not a threat', 'firmware', async (p, f) => {
  await seen(p.getByText('puede cambiar esta pieza si sale una versión más nueva'))
  assert.equal(await p.getByText('perder esta configuración').count(), 0)
  f.answers['POST plans'] = (_, q) => plan({ kind: q.kind })
  await p.getByRole('button', { name: 'Impedírselo' }).click()
  await seen(p.getByText('Un plan'))
  assert.deepEqual(f.asked('POST', 'plans')[0].body, { kind: 'fwupd.guard', block: true })
}, fwupd(false))

const unadvised = firmware((w) => (w.presets = w.presets.filter((y) => y.id !== 'flexible').map((y) => ({ ...y, recommended: false }))))
ui('firmware: with no recommended profile it opens on the first one', 'firmware', async (p, f) => {
  await until(() => p.locator('.choices input').first().isChecked(), true)
  assert.equal(await p.locator('.choices').getByText('Recomendada').count(), 0)
  await p.goto(`${f.url}/#/overview`)
  await seen(panel(p).getByText('3 actualizaciones sin pérdidas previstas'))
}, unadvised)

/** The page of the logs, with whatever the test changes in what the server says of them. */
const logs = (name, edit, run) =>
  ui(`logs: ${name}`, 'monitor/logs', run, {
    setup: (f) => (f.answers[`GET gpus/${b50}/logs`] = (l) => (l.same ? l : (edit(l), l))),
  })
const logLine = (level, text, o = {}) => ({ t: Date.now(), source: 'kernel', level, topic: '', text, ...o })
const allWell = (p) => p.getByText(/^Nada preocupante/)

logs(
  'all is well only when everything was read and understood',
  (l) => (l.found = []),
  async (p, f) => {
    await seen(allWell(p))
    assert.equal(await p.getByText('cuando se le llena la memoria').count(), 0)
    for (const [edit, says] of [
      [{ unknown: 2 }, 'Hay 2 mensajes que Cefiro no conoce'],
      [{ failed: 1 }, 'Un cambio de Cefiro no salió bien'],
      [{ whole: false }, 'Faltan líneas de este arranque'],
      [{ more: true }, 'Todavía falta por leer'],
    ]) {
      f.answers[`GET gpus/${b50}/logs`] = (l) => Object.assign(l, { found: [] }, edit)
      await p.reload()
      await seen(p.getByText(says, { exact: true }))
      assert.equal(await allWell(p).count(), 0, says)
    }
  },
)

logs(
  'what stands out does not depend on the lines that were sent',
  (l) => {
    l.lines = l.lines.slice(-3)
    l.cut = 900
    l.means['hang.wedged'] = { text: x('El driver ha dado la tarjeta por perdida.'), do: x('Apaga las VM.') }
    l.means['fwup.disabled?'] = { text: x('Un controlador de seguridad no contesta.'), do: x('No empieces una actualización.'), page: 'firmware' }
    l.found = [
      { means: 'hang.wedged', level: 'serious', count: 2, last: Date.now(), vfs: [] },
      { means: 'fwup.disabled?', level: 'warn', count: 1, last: Date.now(), vfs: [], unsure: true },
    ]
  },
  async (p) => {
    const found = p.locator('.found li')
    await seen(found.first().getByText('El driver ha dado la tarjeta por perdida.'))
    await seen(found.nth(1).getByText('La línea no dice de qué dispositivo o VM habla, y puede no ser esta tarjeta. Si lo es: no empieces una actualización.'))
    await seen(p.getByText('Faltan 900 líneas de las más antiguas'))
  },
)

logs(
  'the messages that nobody has explained can be looked for',
  (l) => {
    l.unknown = 1
    l.lines.push(logLine('info', 'xe 0000:03:00.0: [drm] *ERROR* something new'))
  },
  async (p) => {
    await p.getByRole('button', { name: 'Verlos' }).click()
    const lines = p.locator('.pane li.line')
    await until(() => lines.count(), 1)
    await seen(lines.getByText('something new'))
  },
)

logs(
  'what could not be read is not taken for nothing',
  (l) => {
    l.rev = 'none'
    l.over = false
    l.lines = l.found = []
    l.boots[0].first = 0
    l.sources[0].reason = x('No se ha podido leer lo que dice el kernel.')
  },
  async (p, f) => {
    await until(() => p.getByText('No se ha podido leer lo que dice el kernel.').filter({ visible: true }).count(), 2)
    assert.equal(await p.getByText('El sistema no ha escrito nada').count(), 0)
    assert.equal(await allWell(p).count(), 0)
    // Without its date, the current start does not get one of 1970.
    const start = p.locator('.filters select').first()
    assert.equal(await start.locator('option').first().innerText(), 'Arranque actual')
    // An earlier start is asked for again until it can be read, and not after that.
    await start.selectOption('-1')
    await seen(p.getByText('No se ha podido leer lo que dice el kernel.'))
    delete f.answers[`GET gpus/${b50}/logs`]
    await seen(p.getByText('Running in SR-IOV PF mode'))
    const n = f.asked('GET', `gpus/${b50}/logs`).length
    await sleep(3500)
    assert.equal(f.asked('GET', `gpus/${b50}/logs`).length, n)
  },
)

logs(
  'the advice is shown also when it is not a problem',
  (l) => {
    l.means['a.b'] = { text: x('Un despiste del driver.'), do: x('Desaparece al actualizar el kernel.'), harmless: true }
    l.lines.push(logLine('info', 'xe 0000:03:00.0: [drm] something harmless', { means: 'a.b' }))
  },
  async (p) => {
    const pane = p.locator('.pane')
    await seen(pane.getByText('Un despiste del driver. No es un problema. Desaparece al actualizar el kernel.'))
    // Errors already repaired may be too many, and the card's own number is not the board's.
    await seen(pane.getByText('Si son muchos, limpia y recoloca la tarjeta'))
    await seen(pane.getByText('Los 8086:e2xx son de la propia tarjeta (8086:e2ff es su conmutador); los demás, de la placa base.'))
  },
)

ui('firmware: the copies of another card stay at hand', 'firmware', async (p) => {
  await seen(p.getByText('De esta tarjeta todavía no tienes ninguna'))
  await seen(p.getByRole('link', { name: 'otra.zip' }))
  assert.equal(await p.getByRole('button', { name: 'Hacer una copia' }).count(), 1)
}, { setup: (f) => {
  firmware((w) => (w.hasBackup = false)).setup(f)
  f.answers[`GET gpus/${b50}/backups`] = () => ['otra.zip']
} })

/** What the server says of a card without figures; more adds those it has. */
const reading = (mode, more = {}) => ({ t: Date.now(), bdf: b50, mode, temps: [], fans: [], power: { card: null, pkg: null, vram: null, cap: null }, gts: [], vram: { total: 16 * 2 ** 30, used: -1, mhz: null, gbps: null }, engines: [], funcs: [], pcie: { rxMbps: null, txMbps: null }, clients: [], ...more })
const updates = (loss) => firmware((w) => {
  w.presets = [{ ...w.presets[0], recommended: true, parts: w.presets[0].parts.map((q) => ({ ...q, status: q.component === 'fwdata' ? 'keep' : 'change', loss: x(q.component === 'fwcode' ? loss : '') })) }]
})
ui('downloads: it looks by itself, without a button', 'downloads', async (p) => {
  await seen(p.getByRole('heading', { name: 'Novedades' }))
  assert.equal(await p.getByRole('button', { name: /mirar ahora|mirando/i }).count(), 0)
})

ui('overview: updates that may take something away are not said to take nothing', 'overview', async (p) => {
  await seen(panel(p).getByText('3 actualizaciones', { exact: true }))
}, updates('Con la nueva es posible el freno a 60 °C; con la tuya no se ha visto'))
ui('overview: updates that take nothing away say so', 'overview', async (p) => {
  await seen(panel(p).getByText('3 actualizaciones sin pérdidas previstas', { exact: true }))
}, updates(''))

ui('monitor: a temperature that has frozen says so on its chart, and nothing is in the way', 'monitor', async (p, f) => {
  past(f, (h) => Object.assign(h.now, { 'temp.pkg': 62, 'temp.vram': 44 }))
  const heat = chart(p, 'Temperaturas')
  const rest = (stale) => f.send('sample', reading('idle', { temps: [{ key: 'pkg', c: 62, stale }, { key: 'vram', c: 44 }] }))
  rest(true)
  await seen(heat.getByText('Puede ser antigua: GPU', { exact: true }))
  await until(() => heat.locator('.heads .old').innerText(), '62 °C')
  assert.equal(await p.locator('.notice').count(), 0)
  assert.equal(await p.getByRole('checkbox').count(), 0)
  rest(false)
  await until(() => heat.locator('.old').count(), 0)
  assert.equal(await heat.getByText('antigua').count(), 0)
})

const figuresOf = (p) => panel(p).locator('.figures > div > dd:not(.ref)').allInnerTexts()
ui('a card that cannot be read shows no figures, and says why', 'overview', async (p, f) => {
  past(f, (h) => Object.keys(h.now).forEach((k) => (h.now[k] = null)))
  const why = p.getByText('La tarjeta no contesta, o se está escribiendo su firmware')
  f.send('sample', reading('live', { temps: [{ key: 'pkg', c: 95 }], fans: [{ n: 1, rpm: 1124 }], power: { card: 48, pkg: null, vram: null, cap: 70 }, engines: [{ class: 'render', pct: 93 }], funcs: [{ n: 1, engines: [{ class: 'render', pct: 93 }] }], hot: true }))
  await until(() => figuresOf(p), ['93 %', '95 °C', '48 W', '1.124 rpm'])
  await seen(p.getByText('pasa de la temperatura de aviso'))
  f.send('sample', reading('silent', { hot: true }))
  await until(() => figuresOf(p), ['–', '–', '–', '–'])
  await seen(why)
  await seen(p.getByText('Una de las tarjetas no contesta'))
  assert.equal(await p.getByText('Las tarjetas funcionan').count(), 0)
  assert.equal(await panel(p).getByText('93 %').count(), 0)
  // The warning stays, for what it was.
  await seen(p.getByText('pasaba de la temperatura de aviso cuando se leyó por última vez'))
  await p.goto(`${f.url}/#/monitor`)
  await seen(why)
  await seen(p.getByText('Mientras se escribe el firmware no apagues ni reinicies el host.'))
  assert.equal(await chart(p, 'Temperaturas').locator('.heads strong').first().innerText(), '–')
})

ui('overview: at rest the load is zero, and at work without counters it is not known', 'overview', async (p, f) => {
  for (const [mode, load] of [['idle', '0 %'], ['live', '–'], ['asleep', '0 %']]) {
    f.send('sample', reading(mode))
    await until(async () => (await figuresOf(p))[0], load, mode)
  }
})

ui('boot: after a failure, a kernel option that has changed is a reason to restart', 'boot', async (p, f) => {
  await seen(p.getByText('Otro reinicio no lo arregla'))
  f.change((s) => (s.boot.params[0].configured = !s.boot.params[0].active))
  await seen(p.getByText('Reinicia para probarla'))
  assert.equal(await p.getByText('Otro reinicio no lo arregla').count(), 0)
}, { setup: (f) => f.change((s) => {
  const g = s.gpus.find((x) => x.bdf === b50), c = s.boot.cards.find((x) => x.bdf === b50)
  Object.assign(s.boot.service, { installed: true, enabled: true, failed: true })
  s.boot.params = [{ param: 'pci=realloc', title: x('t'), body: x('b'), active: false, configured: false, advice: 'optional' }]
  Object.assign(c, { now: 'xe', next: 'sriov', conflicts: [] })
  g.sriov.staged = false
  g.sriov.desired = { vfs: [{ vramMib: 4096, quantumMs: 16, timeoutUs: 16000, driver: 'vfio-pci', label: '' }], hostQuantumMs: 16, hostTimeoutUs: 16000 }
  Object.assign(g, { vfs: [], numVfs: 0 })
}) })

logs(
  'an earlier start is asked for until all of it has been read',
  (l) => {
    l.rev = 'none'
    l.over = false
    l.sources[1].reason = l.sources[2].reason = x('No se ha podido leer. Se vuelve a intentar solo.')
  },
  async (p, f) => {
    const asked = () => f.asked('GET', `gpus/${b50}/logs`).length
    await p.locator('.filters select').first().selectOption('-1')
    await seen(p.locator('.pane').getByText('Running in SR-IOV PF mode'))
    const n = asked()
    await until(() => asked() > n, true, 'it goes on asking')
    delete f.answers[`GET gpus/${b50}/logs`]
    await sleep(3500)
    const end = asked()
    await sleep(3500)
    assert.equal(asked(), end)
  },
)

logs(
  'it says that the earlier starts could not be read',
  (l) => {
    l.boots = []
    l.unlisted = true
  },
  async (p, f) => {
    const says = p.getByText('Todavía no se ha podido leer qué arranques anteriores hay.')
    await seen(says)
    delete f.answers[`GET gpus/${b50}/logs`]
    await p.reload()
    await seen(p.locator('.filters select').first())
    assert.equal(await says.count(), 0)
  },
)

logs(
  'an error that comes back says until which day',
  (l) => {
    const day = 24 * 3600e3
    l.lines = [logLine('info', 'xe 0000:03:00.0: [drm] far apart', { t: Date.now() - 2 * day, count: 2, last: Date.now() }), logLine('info', 'xe 0000:03:00.0: [drm] close', { count: 3, last: Date.now() })]
  },
  async (p) => {
    const until = (text) => p.locator('.pane li.line').filter({ hasText: text }).locator('.times').getAttribute('title')
    assert.match(await until('far apart'), /^Hasta el \d+ \p{L}+, \d\d:\d\d$/u)
    assert.match(await until('close'), /^Hasta las \d\d:\d\d:\d\d$/)
  },
)

// A factory B50: its FW code is older than the brake, and the golden would take the brake away.
const factory = (locked) => (w) => {
  w.protected = locked
  for (const y of w.presets) {
    y.parts.find((v) => v.component === 'fwcode').loss = x('Con la nueva es posible el freno a 60 °C; con la tuya no se ha visto')
    const gain = { label: x('Freno a 60 °C'), before: x('posible'), after: x('no'), effect: 'gain', note: x('') }
    if (y.id === 'flexible') [y.parts.find((v) => v.component === 'fwdata').status, y.changes] = ['change', [gain]]
  }
}
const brakes = (p, preset) => [p.locator('.choices .choice').filter({ has: p.locator(`input[value=${preset}]`) }).getByText('Firmware principal: con la nueva es posible el freno a 60 °C'), p.locator('.does li').filter({ hasText: 'FW code' }).getByText('Con la nueva es posible el freno a 60 °C')]
ui('firmware: what the main firmware takes away is told by its side, also with the lock on', 'firmware', async (p) => {
  for (const id of ['flexible', 'newest']) {
    await p.locator(`.choices input[value=${id}]`).check()
    for (const b of brakes(p, id)) await seen(b)
  }
}, firmware(factory(true)))
ui('firmware: the golden brings back what the main firmware takes away', 'firmware', async (p) => {
  await p.locator('.choices input[value=newest]').check()
  for (const b of brakes(p, 'newest')) await seen(b)
  await p.locator('.choices input[value=flexible]').check()
  await seen(p.locator('.does').getByText('Qué cambia con ella'))
  for (const b of brakes(p, 'flexible')) assert.equal(await b.count(), 0)
}, firmware(factory(false)))

ui('firmware: without profiles, the unlocked configuration is chosen in its own part', 'firmware', async (p) => {
  await seen(p.getByText('Ya se puede elegir otra en «Datos de configuración»'))
  assert.equal(await p.getByText('A medida').count(), 0)
}, { setup: (f) => (survive(f), firmware((w) => ((w.presets = []), (w.protected = false))).setup(f)) })

ui('boot: a failure that the restart solves says so', 'boot', async (p, f) => {
  await seen(p.getByText('Reinicia y actívala en la BIOS'))
  f.change((s) => (s.host.iommu = true))
  await seen(p.getByText('Otro reinicio no lo arregla'))
  // More room solves nothing if there already was, nor while the IOMMU is off.
  const card = (more) => f.change((s) => Object.assign(s.gpus.find((x) => x.bdf === b50), more))
  card({ totalVfs: 2, hwTotalVfs: 2, nextVfs: 24 })
  await sleep(300)
  await seen(p.getByText('Otro reinicio no lo arregla'))
  card({ totalVfs: 0.5, hwTotalVfs: 0.5 })
  await seen(p.getByText('Reinicia y se crearán'))
  assert.equal(await p.getByText('Hacer otro reparto').count(), 0)
  f.change((s) => (s.host.iommu = false))
  await seen(p.getByText('Reinicia y actívala en la BIOS'))
  assert.equal(await p.getByText('Reinicia y se crearán').count(), 0)
}, { setup: (f) => f.change((s) => {
  const g = s.gpus.find((x) => x.bdf === b50), c = s.boot.cards.find((x) => x.bdf === b50)
  Object.assign(s.boot.service, { installed: true, enabled: true, failed: true })
  s.host.iommu = false
  s.boot.params = []
  Object.assign(c, { now: 'xe', next: 'sriov', conflicts: [] })
  g.sriov.desired = { vfs: [{ vramMib: 4096, quantumMs: 16, timeoutUs: 16000, driver: 'vfio-pci', label: '' }], hostQuantumMs: 16, hostTimeoutUs: 16000 }
  Object.assign(g, { vfs: [], numVfs: 0 })
}) })

ui('boot: a VM that would take the whole card is named, and the way out too', 'boot', async (p) => {
  await p.getByRole('button', { name: /Arc Pro B60/ }).click()
  await seen(p.getByText('La tarjeta entera está asignada a win11-games'))
  await seen(p.getByText('elige «Entera para una VM»'))
  await p.getByRole('radio', { name: /Entera para una VM/ }).check()
  // With the option already in, the answer to the question would change nothing.
  await seen(p.getByText('pci=noats').first())
  assert.equal(await p.getByText('¿Se ha colgado el equipo').count(), 0)
})

ui('overview: a card that hangs is told although the diagnosis never answers', 'overview', async (p, f) => {
  await seen(panel(p))
  assert.equal(await p.getByText('Las tarjetas funcionan').count(), 0)
  f.send('sample', reading('silent'))
  await seen(p.getByText('Una de las tarjetas no contesta, o se está escribiendo su firmware'))
}, { setup: (f) => (f.answers['GET doctor'] = () => new Promise(() => {})) })

/** A B50 of Intel and others like it: one of another maker, or one more of the same. */
const alike = (...boards) => (f) => {
  f.state = structuredClone(f.state)
  const g = f.state.gpus[0]
  f.state.gpus = [g, ...boards.map((board, i) => ({ ...structuredClone(g), board, bdf: `0000:${43 + i}:00.0`, vfs: [], numVfs: 0 }))]
  f.answers['GET doctor'] = () => f.state.gpus.map((c) => ({ id: `x${c.bdf}`, gpu: c.bdf, area: '', status: 'warn', title: x('Algo'), detail: x(''), fix: x(''), evidence: c.bdf }))
}
const cardNames = async (p, f, want) => {
  const all = (l) => l.allInnerTexts().then((s) => s.map((n) => n.trim()))
  await until(() => all(p.locator('.what .muted')), want)
  await p.goto(`${f.url}/#/partitions`)
  const full = want.map((n, i) => (/:/.test(n) ? n : `${n} ${f.state.gpus[i].bdf.slice(5)}`))
  await until(() => all(p.locator('.cards [aria-pressed]')), full)
  await p.goto(`${f.url}/#/doctor`)
  await until(() => all(p.locator('.cards.small')), full)
}
ui('two cards of a model go by their makers', 'overview', (p, f) => cardNames(p, f, ['Arc Pro B50 Intel', 'Arc Pro B50 Gunnir LP']), { setup: alike('Gunnir LP') })
ui('two cards of a model and a maker go by their addresses', 'overview', (p, f) => cardNames(p, f, ['Arc Pro B50 Intel 03:00.0', 'Arc Pro B50 Intel 43:00.0', 'Arc Pro B50 Gunnir LP']), { setup: alike('Intel', 'Gunnir LP') })
ui('every page is called as in the menu', 'overview', async (p) => {
  const links = p.locator('aside nav a')
  assert.equal(await links.count(), 9)
  for (const l of await links.all()) {
    await l.click()
    const name = (await l.innerText()).trim()
    await seen(p.getByRole('heading', { name, level: 1, exact: true }))
    await until(() => p.title(), `${name} · Cefiro GPU Manager`)
  }
})
ui('cards of different models go by them', 'overview', async (p) => {
  await until(async () => (await p.locator('.what .muted').allInnerTexts()).sort(), ['Arc Pro B50', 'Arc Pro B60'])
})
ui('partitions: a free one says its address, to give it to a machine', 'partitions', async (p, f) => {
  const { bdf } = f.state.gpus[0].vfs[1]
  assert.equal(await p.getByText(bdf).count(), 0)
  f.change((s) => (s.gpus[0].vfs[1].users = []))
  await seen(p.getByText(`Libre, en ${bdf}`))
})

ui('monitor: how much the card works is told on top of its engines', 'monitor', async (p, f) => {
  let now = { 'engine.render': 12, 'engine.decode': 47 }
  past(f, (h) => Object.keys(h.now).forEach((k) => /^(engine|vf)/.test(k) && (h.now[k] = now ? now[k] ?? 0 : null)))
  const head = chart(p, 'Uso por motor').locator('.heads')
  await until(() => head.innerText(), '47 % sobre todo, vídeo')
  now = { 'engine.render': 0.2 }
  await until(() => head.innerText(), '0 %')
  // At rest it is nothing, as on the overview, also where the counters cannot be read.
  now = null
  await until(() => head.innerText(), '–')
  f.send('sample', reading('idle'))
  await until(() => head.innerText(), '0 %')
  await p.getByRole('button', { name: 'Ampliar Uso por motor' }).click()
  assert.equal(await p.locator('dialog .heads').innerText(), '0 %')
})

/** The demo's three partitions, with some split saved, or none. */
const savedSplit = (edit = () => {}, more = {}) => (f) => {
  f.state = structuredClone(f.state)
  const [g] = f.state.gpus
  g.sriov.desired = { hostQuantumMs: 16, hostTimeoutUs: 16000, vfs: g.vfs.map((v) => ({ vramMib: v.vram / 2 ** 20, quantumMs: v.quantumMs, timeoutUs: v.timeoutUs, driver: 'vfio-pci', label: v.label })) }
  Object.assign(g.sriov, more)
  edit(g.sriov.desired, f.state.boot.cards[0], g)
}
const applying = (p) => p.locator('.foot .btn.primary')
ui('partitions: with nothing changed there is nothing to apply', 'partitions', async (p, f) => {
  await seen(p.getByText('Ya está así', { exact: true }))
  assert.equal(await applying(p).isDisabled(), true)
  await seen(p.getByRole('button', { name: 'Repetirlo en cada arranque' }))
  await p.getByLabel('Nombre de la partición 1').fill('salon')
  await until(() => applying(p).isEnabled(), true)
  assert.equal(await applying(p).innerText(), 'Revisar y aplicar')
  assert.equal(await p.getByText('Ya está así').count(), 0)
  await discard(p).click()
  await until(() => applying(p).isDisabled(), true)
  // A script of the person may be the one that repeats it.
  f.change((s) => (s.boot.cards[0].next = 'sriov'))
  await until(() => p.getByRole('button', { name: 'Repetirlo en cada arranque' }).count(), 0)
  await seen(p.getByText('Ya está así', { exact: true }))
  f.change((s) => (s.boot.cards[0].ours = true))
  await seen(p.getByText('Ya está así, y Cefiro lo repite en cada arranque'))
  // Applying also makes the turns of both units the same, and that is a change.
  f.change((s) => (s.gpus[0].sriov.turnsDiffer = true))
  await until(() => applying(p).isEnabled(), true)
  assert.equal(await applying(p).innerText(), 'Revisar y aplicar')
}, { setup: savedSplit() })
ui('partitions: a split that is not saved can be saved as it is', 'partitions', async (p, f) => {
  await until(() => applying(p).innerText(), 'Guardar este reparto')
  assert.deepEqual((await asked(p, f, applying(p))).sriov.vfs.length, 3)
})
const chosen = (p) => p.locator('table.vfs select').evaluateAll((l) => l.filter((x) => /Prioridad/.test(x.ariaLabel)).map((x) => x.selectedOptions[0].text))
/** The card with the turns of a split, saved or not. */
const turned = (s, c, saved = c) => {
  const [g] = s.gpus
  g.vfs.forEach((v, i) => (v.quantumMs = c.vfs[i].quantumMs))
  g.sriov.pfQuantumMs = c.hostQuantumMs
  g.sriov.desired = saved
}
ui('partitions: the priorities chosen are still there after applying them', 'partitions', async (p, f) => {
  await until(() => count(p), '3')
  await p.locator('summary').getByText('Ajuste fino de los turnos').click()
  await p.getByLabel('Turno normal').selectOption('16')
  const want = ['Máxima', 'Máxima', 'Mínima', 'Mínima']
  for (const [i, name] of want.entries()) await p.getByLabel(i < 3 ? `Prioridad de la partición ${i + 1}` : 'Prioridad del host').selectOption({ label: name })
  let c
  await apply(p, f, review(p), (s) => turned(s, (c = structuredClone(f.asked('POST', 'plans')[0].body.sriov))))
  assert.deepEqual([c.paceMs, c.hostQuantumMs, ...c.vfs.map((v) => v.quantumMs)], [16, 4, 64, 64, 4])
  await p.keyboard.press('Escape')
  await seen(p.getByText('Ya está así'))
  assert.deepEqual(await chosen(p), want)
  assert.equal(await p.getByLabel('Turno normal').inputValue(), '16')
  // Also after coming back to the page.
  await p.reload()
  await until(() => chosen(p), want)
  // A longer normal turn takes all of them along.
  await p.locator('summary').getByText('Ajuste fino de los turnos').click()
  await p.getByLabel('Turno normal').selectOption('32')
  await until(() => chosen(p), want)
}, { setup: savedSplit() })
for (const [name, turns, want] of [
  ['one that a script has favoured', [128, 32, 32, 32], ['Máxima', 'Normal', 'Normal', 'Normal']],
  ['all above the host', [512, 512, 512, 32], ['Máxima', 'Máxima', 'Máxima', 'Mínima']],
  ['all the same', [16, 16, 16, 16], ['Normal', 'Normal', 'Normal', 'Normal']],
  ['one without a limit', [0, 16, 16, 8], ['Sin límite de turno', 'Normal', 'Normal', 'Baja']],
  ['one that is not a priority with a name', [21, 16, 16, 16], ['Alta (21 ms)', 'Normal', 'Normal', 'Normal']],
])
  ui(`partitions: turns whose normal one nobody has said: ${name}`, 'partitions', async (p, f) => {
    await until(() => chosen(p), want)
    assert.equal(await discard(p).count(), 0)
  }, { setup: (f) => {
    savedSplit()(f)
    const c = { vfs: turns.slice(0, 3).map((quantumMs) => ({ quantumMs })), hostQuantumMs: turns[3] }
    turned(f.state, c, null)
  } })
const one = (d) => (d.vfs.length = 1)
for (const [name, more] of [
  ['chosen for a boot that will not come', { other: true, drift: [] }],
  ['that is not in force', { other: true, drift: [x('Guardaste un reparto en 1 partición y ahora mismo hay 3.')] }],
])
  ui(`partitions: does not offer to repeat the present split when it would create another ${name}`, 'partitions', async (p, f) => {
    await seen(p.getByText('Tienes guardado otro, de 1 partición. Si eliges «Repartida para varias VM» en la página Arranque, al arrancar se crea ese y no el de ahora.'))
    assert.equal(await p.getByRole('button', { name: 'Repetirlo en cada arranque' }).count(), 0)
    assert.equal(await count(p), '3')
    assert.equal(await applying(p).innerText(), 'Guardar este reparto')
    assert.equal((await asked(p, f, applying(p))).sriov.vfs.length, 3)
  }, { setup: savedSplit(one, more) })
ui('partitions: a VM that gives its partition back does not make the saved split another one', 'partitions', async (p) => {
  await seen(p.getByText('La partición 1 está disponible para el host'))
  assert.equal(await p.getByText('Tienes guardado otro').count(), 0)
  await seen(p.getByRole('button', { name: 'Repetirlo en cada arranque' }))
  assert.equal(await applying(p).isEnabled(), true)
}, { setup: savedSplit((d, c, g) => (g.vfs[0].driver = 'xe'), { drift: [x('La partición 1 está disponible para el host y sus contenedores y la guardaste reservada para una VM.')] }) })
ui('partitions: a full card can still change what takes no memory', 'partitions', async (p, f) => {
  await p.getByLabel('Nombre de la partición 1').fill('salon')
  await until(() => applying(p).isEnabled(), true)
  assert.equal(await p.getByText('Te pasas en').count(), 0)
  await p.getByLabel('Memoria de la partición 1').fill('8192')
  await seen(p.getByText('Te pasas en'))
  assert.equal(await applying(p).isDisabled(), true)
  await discard(p).click()
  f.change((s) => (s.gpus[0].sriov.turnsDiffer = true))
  await until(() => applying(p).isEnabled(), true)
  assert.equal(await applying(p).innerText(), 'Revisar y aplicar')
}, { setup: savedSplit((d, c, g) => { // a script has left nothing for the host
  g.vfs[0].vram = g.sriov.usableVram - g.vfs[1].vram - g.vfs[2].vram
  d.vfs[0].vramMib = g.vfs[0].vram / 2 ** 20
}) })
ui('partitions: a split that fits after the reboot says why it cannot be applied yet', 'partitions', async (p, f) => {
  await seen(p.getByText('Este reparto cabe después de reiniciar'))
  assert.equal(await p.getByText('El reparto actual no es el que guardaste').count(), 0)
  await seen(p.getByText('Ahora la tarjeta admite 2 particiones. Con la configuración que has escrito admite 24, desde el próximo arranque. Hasta entonces no se puede aplicar.'))
  assert.equal(await applying(p).isDisabled(), true)
  f.change((s) => ((s.gpus[0].sriov.staged = true), (s.boot.cards[0].next = 'sriov')))
  await seen(p.getByText('Este reparto se creará al reiniciar'))
  assert.equal(await p.getByText('aplícalo desde esta página').count(), 0)
}, { setup: savedSplit((d, c, g) => Object.assign(g, { vfs: [], numVfs: 0, totalVfs: 2, hwTotalVfs: 2, nextVfs: 24 }), { drift: [x('Guardaste un reparto en 3 particiones y ahora mismo hay 0.')] }) })
ui('partitions: those that do not work are made again, and the page says so', 'partitions', async (p) => {
  await seen(p.getByText('Las particiones se crearon a medias y no funcionan'))
  assert.equal(await applying(p).innerText(), 'Revisar y aplicar')
}, { setup: (f) => ((f.state = structuredClone(f.state)), (f.state.gpus[0].sriov.broken = true)) })
ui('partitions: those that do not work are not advised to be kept when another split is saved', 'partitions', async (p) => {
  await seen(p.getByText('El reparto actual no es el que guardaste'))
  await seen(p.getByText('Las particiones se crearon a medias y no funcionan'))
  assert.equal(await p.getByText('sin cambiar nada').count(), 0)
}, { setup: savedSplit((d) => d.vfs.pop(), { other: true, broken: true, drift: [x('Guardaste un reparto en 2 particiones y ahora mismo hay 3.')] }) })
ui('partitions: the present split is not said to be repeated when another one waits for the reboot', 'partitions', async (p) => {
  await seen(p.getByText('Al reiniciar habrá otro reparto, de 1 partición'))
  assert.equal(await applying(p).innerText(), 'Guardar este reparto')
  assert.equal(await applying(p).isEnabled(), true)
  assert.equal(await p.getByText('lo repite en cada arranque').count(), 0)
}, waiting(3))

/** The charts of the last quarter of an hour, with these lines in the logs. */
const marked = (name, lines, run) =>
  ui(`monitor: ${name}`, 'monitor', run, {
    setup: (f) => {
      f.answers[`GET gpus/${b50}/logs`] = (l) => (l.same ? l : Object.assign(l, { lines: lines(), means: { bad: { text: x('Algo ha fallado'), do: x('') }, odd: { text: x('Algo va lento'), do: x('') }, 'pass.reset': { text: x('Se reinicia'), do: x('') } } }))
    },
  })
const ago = (minutes) => Date.now() - minutes * 60e3
const says = (p) => p.getByText('Las líneas verticales de puntos son')
/** The marks of a chart, by their class, in the order in which they happened. */
const flags = (p) => chart(p, 'Temperaturas').locator('.flag').evaluateAll((all) => all.map((g) => [+g.querySelector('line').getAttribute('x1'), g.classList[1]]).sort((a, b) => a[0] - b[0]).map((a) => a[1]))

marked(
  'what is normal does not look like a warning, and the page says what the marks are',
  () => [logLine('info', 'took', { t: ago(12), means: 'pass.reset', vf: 1 }), logLine('info', '', { t: ago(9), source: 'cefiro', own: x('Ajustar las particiones') }), logLine('warn', 'slow', { t: ago(6), means: 'odd' }), logLine('serious', 'bad', { t: ago(3), means: 'bad' }), logLine('info', 'took', { t: ago(3), means: 'pass.reset', vf: 1 }), logLine('ok', 'fine', { t: ago(1) })],
  async (p) => {
    await until(() => flags(p), ['info', 'info', 'warn', 'serious'])
    const colours = await chart(p, 'Temperaturas').locator('.flag line').evaluateAll((all) => new Set(all.map((x) => getComputedStyle(x).stroke)).size)
    assert.equal(colours, 3)
    await p.getByRole('button', { name: 'Ayuda: Las líneas de las gráficas' }).click()
    await seen(says(p))
    await p.keyboard.press('Escape')
    // What it is does not depend on the colour, and the worst goes first.
    const plot = chart(p, 'Temperaturas').locator('.plot > svg'), box = await plot.boundingBox()
    await plot.hover({ position: { x: +(await chart(p, 'Temperaturas').locator('.flag.serious line').getAttribute('x1')), y: box.height / 2 } })
    const told = chart(p, 'Temperaturas').locator('.said li')
    assert.equal(await told.first().innerText(), 'Algo ha fallado')
    assert.match(await told.nth(1).innerText(), /^Una máquina toma o deja/)
    await p.getByRole('button', { name: 'Ayuda: Las líneas de las gráficas' }).click()
    await p.getByRole('link', { name: 'Ver en Registros' }).click()
    await seen(p.locator('.pane'))
  },
)

marked('without marks there is nothing to explain', () => [logLine('serious', 'bad', { t: ago(40), means: 'bad' })], async (p, f) => {
  await seen(chart(p, 'Temperaturas'))
  await until(() => f.asked('GET', `gpus/${b50}/logs`).length > 0, true)
  await sleep(500)
  assert.deepEqual(await flags(p), [])
  assert.equal(await says(p).count(), 0)
})

marked(
  'an error that goes on repeating has a mark where it was last seen',
  () => [logLine('warn', 'slow', { t: ago(25), last: ago(4), count: 8, means: 'odd' }), logLine('serious', 'bad', { t: ago(10), last: ago(7), count: 3, means: 'bad' }), logLine('serious', 'bad again', { t: ago(0), means: 'bad' })],
  (p) => until(() => flags(p), ['serious', 'serious', 'warn', 'serious']),
)

logs(
  'lines that are missing may only be ones that could not be read',
  (l) => Object.assign(l, { found: [], whole: false }),
  (p) => until(() => p.getByText('ya no se guardan o no se han podido leer').count(), 2),
)

logs(
  'how many the kernel left out goes with the count',
  (l) => {
    l.means.bus = { text: x('Un error del bus.'), do: x('Si salen unos pocos, no hagas nada.') }
    l.found = [{ means: 'bus', level: 'warn', count: 20, unwritten: 9143, last: Date.now(), vfs: [] }, { means: 'bus', level: 'warn', count: 20, last: Date.now(), vfs: [], unsure: true }]
  },
  async (p) => {
    const found = p.locator('.found li')
    await seen(found.first().getByText(/^20 veces, la última el .*\. El kernel dejó sin escribir otras 9\.143 parecidas\.$/))
    assert.equal(await found.nth(1).getByText('El kernel dejó').count(), 0)
  },
)

// The two 203.37 of the B50: the profile with the golden leads through another one.
const dataOf = (y) => y.parts.find((v) => v.component === 'fwdata')
const flexible = (w) => w.presets.find((y) => y.id === 'flexible')
const twoSteps = (edit = () => {}) => firmware((w) => {
  publicOne(w)
  w.protected = false
  const y = flexible(w), d = dataOf(y)
  const via = { ...d, now: '203.37', version: '203.41', vfs: 2, golden: false, status: 'change', sha256: 'step-1', published: '2026-02-23' }
  Object.assign(d, { now: '203.37', status: 'change', sha256: 'step-2', via })
  y.sources = []
  edit(w, d, y)
})
const does = (p) => p.locator('.does')
const choice = (p, id) => p.locator('.choices .choice').filter({ has: p.locator(`input[value=${id}]`) })
ui('firmware: the golden that takes two steps starts with the first one', 'firmware', async (p, f) => {
  await seen((await told(p, 'Máxima flexibilidad')).getByText('24 particiones, el máximo que se conoce, tras el segundo paso'))
  await p.keyboard.press('Escape')
  await seen(choice(p, 'flexible').getByText('Son dos pasos: primero la 203.41 y, cuando el equipo vuelva a arrancar, la golden'))
  const row = does(p).locator('li').filter({ hasText: 'FWDATA' }).first()
  await seen(row.getByText('203.37 → 203.41'))
  await seen(row.getByText('Paso 1 de 2'))
  await seen(row.getByText('esta misma página te ofrecerá el paso 2: la golden, con 24 particiones. Antes tendrás que quitar otra vez el bloqueo.'))
  f.answers['POST plans'] = () => plan({ kind: 'firmware.flash' })
  await p.getByRole('button', { name: 'Revisar el paso 1 de 2' }).click()
  await seen(p.getByText('Un plan'))
  const { images } = f.asked('POST', 'plans')[0].body
  assert.deepEqual([images.length, images.at(-1), images.includes('step-2')], [4, 'step-1', false])
}, twoSteps())
ui('firmware: nobody starts the first step without having the second', 'firmware', async (p) => {
  await seen(p.getByText('Antes de empezar se descargan las dos'))
  await seen(does(p).getByRole('button', { name: 'Descargar lo que falta (808 MB)' }))
  assert.equal(await p.getByRole('button', { name: 'Revisar el paso 1 de 2' }).count(), 0)
}, twoSteps((w, d, y) => {
  d.sha256 = ''
  y.sources = [{ id: 'intel-8804', name: 'Intel driver 101.8804', bytes: 808e6, date: '', notes: x(''), golden: true, have: false }]
}))

// The rest is up to date, and the configuration cannot be written now.
const held = (edit = () => {}) => firmware((w) => {
  publicOne(w)
  w.protected = false
  const y = flexible(w)
  for (const v of y.parts) v.status = 'same'
  Object.assign(dataOf(y), { status: 'blocked', why: x('La FWDATA ha cambiado y falta reiniciar'), fix: x('Reinicia el equipo y vuelve aquí.'), sha256: '' })
  y.sources = []
  edit(w, y)
})
ui('firmware: a profile that cannot be written is not one that you have', 'firmware', async (p) => {
  const card = choice(p, 'flexible')
  await seen(card.getByText('La FWDATA ha cambiado y falta reiniciar'))
  for (const no of ['Ya la tienes', 'Recomendada', 'el máximo que se conoce']) assert.equal(await card.getByText(no).count(), 0, no)
  await seen(does(p).getByText('Ahora no se puede: arriba tienes el motivo'))
  assert.equal(await does(p).getByText('Ya está así').count(), 0)
}, held())
ui('firmware: the image to have before the restart can be downloaded from its profile', 'firmware', async (p) => {
  await seen(does(p).getByRole('button', { name: 'Descargar lo que falta (808 MB)' }))
}, held((w, y) => (y.sources = [{ id: 'intel-8804', name: 'Intel driver 101.8804', bytes: 808e6, date: '', notes: x(''), golden: true, have: false }])))

ui('firmware: with the lock on, the button says that the golden is left out', 'firmware', async (p) => {
  await seen(does(p).getByRole('button', { name: 'Revisar los cambios, sin la golden' }))
  await seen(does(p).getByText('Si también la quieres, desbloquea antes la configuración'))
  await choice(p, 'newest').locator('input').check()
  await seen(does(p).getByRole('button', { name: 'Revisar los cambios', exact: true }))
}, firmware((w) => (publicOne(w), (w.protected = true), (dataOf(flexible(w)).status = 'change'))))

ui('firmware: the golden is not sold for what any other also gives', 'firmware', async (p) => {
  const card = choice(p, 'flexible')
  await seen((await told(p, 'Máxima flexibilidad')).getByText('Sin el freno a 60 °C, según cuentan varios dueños (Intel no lo ha confirmado)'))
  assert.equal(await p.locator('.choices').getByText(/ajustable|límites/).count(), 0)
  assert.deepEqual(await p.locator('dl.profile dt').allInnerTexts(), ['Particiones', 'Ventana de cada una', 'Rango de temperatura declarado', 'Rango de consumo declarado'])
  await p.keyboard.press('Escape')
  await seen((await cardHelp(p)).getByText('El consumo se puede bajar con cualquier configuración'))
})
ui('firmware: two profiles that would write the same say so', 'firmware', async (p) => {
  await seen(choice(p, 'newest').getByText('3 piezas por actualizar, las mismas que en «Máxima flexibilidad»'))
  await seen((await told(p, 'Más nueva y estable')).getByText('Hoy la más nueva es también la estable'))
  assert.equal(await choice(p, 'flexible').getByText('las mismas que').count(), 0)
})
ui('firmware: unlocked, they no longer write the same', 'firmware', async (p) => {
  await seen(choice(p, 'newest').getByText('4 piezas por actualizar', { exact: true }))
}, firmware((w) => (w.protected = false)))

ui('firmware: there is nothing alarming about the image that is installed', 'firmware', async (p) => {
  await custom(p)
  for (const a of await p.locator('.parts article').all()) await a.locator('summary, .line').first().click()
  await seen(p.locator('.parts article').last().getByText('Es la que ya lleva la tarjeta: no hay nada que hacer con ella'))
  assert.equal(await p.locator('.parts .notice.block').count(), 0)
})

// Downloads.
const nothing = { es: '', en: '' }
const missing = (o) => ({ kind: 'firmware.fetch', id: 'lvfs-21.1190', name: 'LVFS 21.1190', bytes: 17e6, golden: false, why: x('Es más nueva que la tuya'), notes: nothing, status: 'next', say: nothing, again: false, ...o })
const downloads = (change) => (f) => (f.answers['GET downloads'] = (was) => change(structuredClone(was)) ?? was)
/** The answer that the page gets, changed. */
const with_ = (o) => downloads((d) => Object.assign(d, o(d)))
const li = (p, name) => p.locator('main li').filter({ hasText: name })

ui('downloads: how the last look went is never taken for nothing new', 'downloads', async (p, f) => {
  await seen(p.getByText('Sin novedades'))
  for (const [status, says] of [['unreachable', 'El servidor no responde'], ['refused', 'El servidor ha rechazado la petición'], ['failed', 'No se ha podido comprobar'], ['', 'Todavía no ha mirado']]) {
    with_((d) => ({ looks: [{ ...d.looks[0], status, error: status ? x('Pasó algo') : nothing }, d.looks[1]] }))(f)
    f.send('downloads', {})
    await seen(p.getByText(says))
    assert.equal(await p.getByText('Sin novedades').count(), 0)
    assert.equal(await p.getByText('Pasó algo').count(), status ? 1 : 0)
  }
  with_((d) => ({ looks: [{ ...d.looks[0], found: ['LVFS 21.1190'] }, d.looks[1]] }))(f)
  f.send('downloads', {})
  await seen(p.getByText('Novedades: LVFS 21.1190'))
})

ui('downloads: every missing thing says how it is and what can be done', 'downloads', async (p) => {
  for (const [name, says, button] of [['A1', 'Cefiro lo descargará en unos minutos', ''], ['A2', 'Desempaquetarlo necesita memoria', 'Descargar'], ['A3', 'Se cortó. Lo intentará otra vez mañana.', 'Descargar'],
    ['A4', 'Ya no existe', 'Descargar'], ['A5', 'Has parado esta descarga', 'Descargar'], ['A6', '', 'Descargar'], ['A7', '40 %', 'Parar']]) {
    const row = li(p, name)
    if (says) await seen(row.getByText(says))
    assert.equal(await row.getByRole('button', { name: /^(Descargar|Parar)/ }).count(), button ? 1 : 0, name)
    if (button) await seen(row.getByRole('button', { name: new RegExp('^' + button) }))
  }
  assert.equal(await p.getByText('Todo descargado').count(), 0)
}, {
  setup: (f) => {
    with_(() => ({ missing: [missing({ id: '1', name: 'A1' }), missing({ id: '2', name: 'A2', status: 'waiting', say: x('Desempaquetarlo necesita memoria') }), missing({ id: '3', name: 'A3', status: 'failed', say: x('Se cortó.'), again: true }),
      missing({ id: '4', name: 'A4', status: 'failed', say: x('Ya no existe') }), missing({ id: '5', name: 'A5', status: 'stopped' }), missing({ id: '6', name: 'A6', status: 'ask' }), missing({ id: '7', name: 'A7', status: 'running', job: 'J7' })] }))(f)
    f.answers['GET jobs'] = () => [job({ id: 'J7', auto: true, steps: [{ title: x('Bajando el paquete'), status: 'running', progress: 0.4 }] })]
  },
})

ui('downloads: what somebody asks for goes through its plan, and what is running can be stopped', 'downloads', async (p, f) => {
  f.answers['POST plans'] = () => plan({ kind: 'firmware.fetch' })
  await li(p, 'LVFS 21.1190').getByRole('button', { name: /Descargar/ }).click()
  await seen(p.getByRole('dialog'))
  assert.deepEqual(f.seen.findLast((q) => q.path === 'plans').body, { kind: 'firmware.fetch', source: 'lvfs-21.1190' })
  await p.keyboard.press('Escape')
  await li(p, 'Otra').getByRole('button', { name: 'Parar' }).click()
  await until(() => f.seen.some((q) => q.method === 'POST' && q.path === 'jobs/J7/cancel'), true)
}, { setup: (f) => {
  with_(() => ({ missing: [missing({ status: 'ask' }), missing({ id: '7', name: 'Otra', status: 'running', job: 'J7' })] }))(f)
  f.answers['POST jobs/J7/cancel'] = () => new Reply(204)
} })

ui('downloads: what Cefiro does by itself is chosen there', 'downloads', async (p, f) => {
  f.answers['PUT config/settings'] = () => new Reply(204)
  await p.getByRole('button', { name: 'Solo avisar' }).click()
  await until(() => f.seen.findLast((q) => q.method === 'PUT')?.body, { downloads: 'notify' })
  await p.getByRole('checkbox', { name: 'Drivers de Intel' }).click()
  await until(() => f.seen.findLast((q) => q.method === 'PUT')?.body, { intelNews: true })
  with_(() => ({ mode: 'off' }))(f)
  f.send('downloads', {})
  await seen(p.getByText('La búsqueda automática está desactivada'))
  assert.equal(await p.getByRole('button', { name: 'Desactivado' }).getAttribute('aria-pressed'), 'true')
})

const linked = (link) => with_((d) => ({ drivers: d.drivers.map((x, i) => (i ? x : { ...x, link })) }))
ui('downloads: a VM gets the driver of its partition through a link, and one with the whole card gets a warning', 'downloads', async (p, f) => {
  await seen(p.getByText('El instalador de Intel puede cambiar el firmware desde win11-games'))
  const row = li(p, 'Para win11-desktop')
  await row.getByRole('button', { name: 'Enlace para la VM' }).click()
  await until(() => f.seen.some((q) => q.method === 'POST' && q.path === 'downloads/drivers/windows-8314/link'), true)
  linked({ code: 'abcdefghij', until: '2026-12-25T10:00:00Z' })(f)
  f.send('downloads', {})
  await seen(row.getByText(`${f.url}/d/abcdefghij`))
  // By this name the VM would call itself.
  await seen(row.getByText('cambia «127.0.0.1» por la dirección de este equipo'))
  await row.getByRole('button', { name: 'Anularlo ya' }).click()
  await until(() => f.seen.some((q) => q.method === 'DELETE' && q.path === 'downloads/drivers/windows-8314/link'), true)
}, { setup: (f) => {
  linked(undefined)(f)
  f.answers['POST downloads/drivers/windows-8314/link'] = f.answers['DELETE downloads/drivers/windows-8314/link'] = () => new Reply(204)
} })

ui('a download that nobody asked for neither opens a window nor takes the page', 'firmware', async (p, f) => {
  const own = (o) => job({ id: 'own', kind: 'firmware.fetch', auto: true, title: x('Descargar el firmware'), ...o })
  await seen(p.getByRole('heading', { name: 'Firmware', exact: true }))
  assert.equal(await p.getByRole('dialog').count(), 0)
  assert.equal(await p.locator('.running').count(), 0)
  f.send('job', own({ status: 'failed', finished: new Date().toISOString(), error: x('Se cortó') }))
  await sleep(600)
  assert.equal(await p.getByRole('dialog').count(), 0)
}, { setup: (f) => (f.answers['GET jobs'] = () => [job({ id: 'own', kind: 'firmware.fetch', auto: true })]) })

ui('help: a question mark tells more, and goes away with Escape or a click elsewhere', 'downloads', async (p) => {
  const mark = p.getByRole('button', { name: 'Ayuda: Novedades' })
  const box = p.locator(':popover-open')
  await mark.focus()
  await p.keyboard.press('Enter')
  await seen(box.getByText('Una vez al día'))
  await p.keyboard.press('Escape')
  await until(() => box.count(), 0)
  assert.equal(await mark.evaluate((e) => e === document.activeElement), true)
  await mark.click()
  await seen(box)
  await p.getByRole('heading', { name: 'Para tus tarjetas' }).click()
  await until(() => box.count(), 0)
})

for (const [name, hash] of [['overview', 'overview'], ['monitor', 'monitor'], ['partitions', 'partitions'], ['firmware', 'firmware'], ['boot', 'boot'], ['tuning', 'tuning'], ['downloads', 'downloads'], ['diagnostics', 'doctor'], ['settings', 'settings']]) {
  ui(`help: on a phone, every box of ${name} fits on the screen`, hash, async (p) => {
    await seen(p.locator('main h1'))
    await sleep(500)
    const marks = p.locator('main .help > button:visible')
    for (let i = 0; i < (await marks.count()); i++) {
      await marks.nth(i).click()
      const box = p.locator(':popover-open')
      await seen(box)
      await until(() => box.evaluate((e) => { const r = e.getBoundingClientRect(); return r.left >= 0 && r.right <= innerWidth && r.top >= 0 && r.bottom <= innerHeight && getComputedStyle(e).opacity === '1' }), true, await marks.nth(i).getAttribute('aria-label'))
      assert.notEqual((await box.innerText()).trim(), '')
      await p.keyboard.press('Escape')
      await until(() => box.count(), 0)
    }
  }, phone)
}

ui('partitions: another tab finishing a split keeps the local draft', 'partitions', async (p, f) => {
  await p.getByLabel('Añadir una').click()
  const label = p.getByLabel('Nombre de la partición 1')
  await label.fill('borrador')
  f.state.gpus[0].vfs[0].label = 'guardado por otra pestaña'
  const reads = f.asked('GET', 'state').length
  f.send('job', done({ id: 'external', kind: 'sriov.apply', gpu: b50 }))
  await until(() => f.asked('GET', 'state').length > reads, true)
  await sleep(350)
  assert.equal(await count(p), '4')
  assert.equal(await label.inputValue(), 'borrador')
})

ui('partitions: changing the normal turn preserves unlimited turns', 'partitions', async (p, f) => {
  await seen(p.getByText('Hay turnos sin límite'))
  await p.getByText('Ajuste fino de los turnos', { exact: true }).click()
  assert.equal(await p.getByText('Espera máxima:').count(), 0)
  await p.locator('select[aria-describedby=why-pace]').selectOption('4')
  f.answers['POST plans'] = () => plan({ kind: 'sriov.apply' })
  await review(p).click()
  await seen(p.getByText('Un plan'))
  assert.deepEqual(f.asked('POST', 'plans')[0].body.sriov.vfs.map((v) => v.quantumMs), [0, 4, 4])
}, { setup: (f) => { f.state.gpus[0].vfs[0].quantumMs = 0 } })

ui('partitions: repeated blocking notices still explain every empty partition', 'partitions', async (p, f) => {
  for (const i of [1, 2]) await p.getByLabel('Memoria de la partición ' + i, { exact: true }).fill('0')
  await seen(p.getByText('Hay particiones sin memoria.', { exact: false }))
  f.answers['POST plans'] = (_, q) => plan({
    kind: q.kind,
    notices: q.sriov.vfs.flatMap((v, i) => v.vramMib ? [] : [{
      code: 'vram-zero', level: 'block', title: x('Sin memoria'), body: x('Falta memoria en la partición ' + (i + 1)),
    }]),
  })
  await review(p).click()
  await seen(p.getByText('Un plan'))
  assert.equal(await p.getByText(/Falta memoria en la partición/).count(), 2)
  assert.equal(await p.getByRole('button', { name: 'No se puede aplicar todavía' }).isDisabled(), true)
})

ui('overview: a failure beyond the first five findings comes first and opens the affected card', 'overview', async (p, f) => {
  const rows = p.locator('.findings li')
  await until(() => rows.count(), 5)
  await seen(p.getByRole('link', { name: 'Ver los 6 avisos' }))
  await seen(rows.first().getByText('Revisar el reparto'))
  await rows.first().getByRole('link').click()
  await seen(p.locator('.cards [aria-pressed=true]').getByText(f.state.gpus[1].bdf.slice(5)))
}, { setup: (f) => {
  cards(2)(f)
  f.answers['GET doctor'] = () => Array.from({ length: 6 }, (_, i) => ({
    id: String(i), status: i === 5 ? 'fail' : 'warn', title: x(i === 5 ? 'Revisar el reparto' : 'Aviso'),
    gpu: f.state.gpus[1].bdf, page: 'partitions',
  }))
} })

ui('overview: a failed diagnosis never gives an all-clear', 'overview', async (p) => {
  await seen(p.getByText('No se pudo completar el diagnóstico'))
  await seen(p.getByText('Lectura interrumpida', { exact: false }))
  assert.equal(await p.getByText(/funcionan? y no hay nada pendiente/).count(), 0)
}, { setup: (f) => { f.answers['GET doctor'] = () => new Reply(500, { error: x('Lectura interrumpida') }) } })

ui('overview: long partition labels remain readable on a phone', 'overview', async (p) => {
  await seen(panel(p).locator('.legend').getByText(/transcodificacion-del-salon/))
  assert.ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
}, { ...phone, setup: (f) => { f.state.gpus[0].vfs[1].label = 'transcodificacion-del-salon' } })

ui('overview: a trend keeps gaps in the history and disappears when readings stop', 'overview', async (p, f) => {
  past(f, (h) => { h.series = { 'engine.render': [12, 25, null, null, null, 44, 55] } })
  f.send('sample', reading('live', { engines: [{ class: 'render', pct: 74 }] }))
  const card = panel(p)
  await seen(card.getByText('Gráficas de los últimos 5 min'))
  await until(() => card.locator('.trend path[stroke]').count(), 2)
  assert.equal((await figuresOf(p))[0], '74 %')
  f.send('sample', reading('silent'))
  await until(() => card.locator('.trend').count(), 0)
  assert.equal((await figuresOf(p))[0], '–')
})

ui('a keyboard user can skip navigation and change language without losing a draft or card context', 'partitions', async (p, f) => {
  await p.keyboard.press('Tab')
  await seen(p.locator('.skip:focus'))
  await p.keyboard.press('Enter')
  await seen(p.locator('main:focus'))
  await p.getByLabel('Añadir una').click()
  await p.getByRole('button', { name: 'Cambiar idioma a inglés' }).click()
  await seen(p.getByRole('heading', { name: 'Partitions', exact: true }))
  assert.equal(await count(p), '4')
  await seen(p.locator('.single').getByText(b50.slice(5)))
  await p.getByRole('button', { name: 'Switch language to Spanish' }).click()
  f.answers['POST plans'] = () => plan({ kind: 'sriov.apply' })
  await review(p).click()
  await seen(p.locator('dialog').getByText([f.state.host.hostname, b50].join(' · ')))
}, { setup: cards(1) })

ui('monitor: arrow keys inspect readings and Escape dismisses them on a narrow screen', 'monitor', async (p) => {
  const plot = p.locator('.plot').first()
  await plot.locator('svg').first().press('ArrowLeft')
  await seen(plot.locator('.tip'))
  await p.keyboard.press('Escape')
  await until(() => plot.locator('.tip').count(), 0)
}, phone)

ui('partitions: no time estimates with an unlimited host timeout or driver-controlled scheduling', 'partitions', async (p, f) => {
  const split = p.getByRole('group', { name: 'Parte del tiempo de GPU' })
  const warning = p.getByText('Hay turnos sin límite')
  await seen(warning)
  assert.equal(await split.count(), 0)
  f.change((s) => { s.gpus[0].sriov.canSched = false })
  await seen(p.getByText('El driver gestiona los turnos.', { exact: false }))
  assert.equal(await warning.count(), 0)
  assert.equal(await split.count(), 0)
}, { setup: (f) => { f.state.gpus[0].sriov.pfTimeoutUs = 0 } })
