const $ = s => document.querySelector(s)
const estado = { filtro: '', limite: null, abertas: new Set(), vistas: new Map(), antigas: [], destinos: [] }
let chave = sessionStorage.getItem('chave')

function el(tag, props = {}, ...filhos) {
  const e = Object.assign(document.createElement(tag), props)
  e.append(...filhos.flat().filter(f => f != null && f !== false))
  return e
}

async function api(metodo, caminho, corpo) {
  let r
  try {
    r = await fetch('v1/' + caminho, { method: metodo, headers: { Authorization: 'Bearer ' + chave }, body: corpo === undefined ? undefined : typeof corpo === 'string' ? corpo : JSON.stringify(corpo) })
  } catch { throw new Error('O Entregador não respondeu. Tentando de novo.') }
  const dados = r.status === 204 ? null : await r.json().catch(() => ({}))
  if (r.ok) return dados
  if (r.status === 401) { sair(); throw new Error('Esta chave não confere.') }
  throw new Error(dados.erro || 'Algo deu errado. Tente de novo.')
}

const hora = new Intl.DateTimeFormat('pt-BR', { hour: '2-digit', minute: '2-digit' })
const diaHora = new Intl.DateTimeFormat('pt-BR', { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit' })
const numero = new Intl.NumberFormat('pt-BR')
const quantos = (n, um, varios) => `${numero.format(n)} ${n === 1 ? um : varios}`
const hoje = d => new Date(d).toDateString() === new Date().toDateString()
const quando = d => (hoje(d) ? 'às ' + hora.format(new Date(d)) : 'em ' + diaHora.format(new Date(d)).slice(0, -3))
const carimbou = t => (t.codigo >= 200 && t.codigo < 300)

function espera(ate) {
  const s = Math.ceil((new Date(ate) - Date.now()) / 1000)
  if (s <= 0) return 'agora'
  if (s < 90) return `em ${s} s`
  if (s < 5400) return `em ${Math.round(s / 60)} min`
  return `em ${Math.round(s / 3600)} h`
}

function fim(e) {
  const n = e.tentativas.length, ultima = e.tentativas.at(-1)
  if (e.estado === 'entregue') return n > 1 ? `Entregue ${quando(ultima.feitaEm)}, na ${n}ª tentativa` : `Entregue ${ultima ? quando(ultima.feitaEm) : ''}`
  if (e.estado === 'desistiu') return `Não chegou, depois de ${quantos(n, 'tentativa', 'tentativas')}`
  if (e.emAndamento) return 'Enviando agora'
  if (!e.destinoAtivo) return 'Guardado até o destino ser reativado'
  return n ? `Nova tentativa ${espera(e.proximaEm)}` : 'Na fila'
}

function nomeDestino(e) {
  const d = estado.destinos.find(d => d.id === e.destino)
  return d?.descricao || e.url
}

function carimbo(t, id) {
  const c = el('span', { className: 'carimbo' + (carimbou(t) ? ' bom' : '') }, carimbou(t) ? 'chegou' : t.codigo ? 'voltou' : 'sem', el('b', {}, t.codigo ?? 'sinal'), hora.format(new Date(t.feitaEm)))
  c.style.setProperty('--giro', ((id * 31 + t.numero * 47) % 25 - 12) + 'deg')
  return c
}

function envelope(e, novo) {
  const ultimas = e.tentativas.slice(-3), antes = e.tentativas.length - ultimas.length
  const situacao = el('p', { className: 'fim' }, fim(e))
  if (e.estado === 'pendente') situacao.dataset.id = e.id
  const verso = el('div', { className: 'verso' })
  const d = el('details', { className: `envelope ${e.estado}${novo ? ' novo' : ''}` },
    el('summary', { className: 'frente' },
      el('div', {}, el('p', { className: 'tipo' }, e.tipo), el('p', { className: 'para' }, nomeDestino(e)), situacao),
      el('div', { className: 'carimbos' }, antes > 0 && el('span', { className: 'antes', title: `Mais ${quantos(antes, 'tentativa', 'tentativas')} antes` }, '+' + antes), ultimas.map(t => carimbo(t, e.id)))),
    verso)
  d.open = estado.abertas.has(e.id)
  if (d.open) abrir(e, verso)
  d.addEventListener('toggle', () => {
    if (d.open === estado.abertas.has(e.id)) return
    d.open ? estado.abertas.add(e.id) : estado.abertas.delete(e.id)
    if (d.open) abrir(e, verso)
  })
  return d
}

function abrir(e, verso) {
  const repetir = el('button', { type: 'button', disabled: e.emAndamento }, e.estado === 'pendente' ? 'Tentar agora' : 'Enviar de novo')
  const erro = el('p', { className: 'erro' })
  erro.setAttribute('role', 'alert')
  repetir.onclick = () => tentar(erro, async () => { await api('POST', `entregas/${e.id}/repetir`); await atualizar() })
  const corpo = el('pre', {}, estado.vistas.get(e.id)?.corpo ?? 'Carregando o conteúdo…')
  verso.replaceChildren(
    el('p', { className: 'para' }, 'Para ' + e.url),
    el('ol', {}, e.tentativas.map(t => el('li', {}, el('span', {}, diaHora.format(new Date(t.feitaEm))),
      el('span', {}, t.erro ?? (carimbou(t) ? `Aceito (${t.codigo})` : `Respondeu ${t.codigo}`), t.resposta && el('span', { className: 'resposta' }, t.resposta)), el('span', {}, `${numero.format(t.duracaoMs)} ms`)))),
    corpo, repetir, erro)
  if (!estado.vistas.get(e.id)?.corpo) api('GET', 'entregas/' + e.id).then(c => {
    corpo.textContent = JSON.stringify(c.corpo, null, 2)
    const v = estado.vistas.get(e.id); if (v) v.corpo = corpo.textContent
  }, x => { corpo.textContent = x.message })
}

function mostrarEntregas(itens) {
  const lista = $('#lista'), primeira = estado.vistas.size === 0, atuais = new Set(itens.map(e => e.id))
  for (const [id, v] of estado.vistas) if (!atuais.has(id)) { v.no.remove(); estado.vistas.delete(id) }
  itens.forEach((e, i) => {
    const marca = JSON.stringify([e, nomeDestino(e)]), v = estado.vistas.get(e.id)
    if (v?.marca !== marca) {
      const foco = v?.no.contains(document.activeElement) && document.activeElement.tagName
      const no = el('li', {}, envelope(e, !primeira && v?.tentativas !== e.tentativas.length))
      estado.vistas.set(e.id, { ...v, no, marca, e, tentativas: e.tentativas.length })
      v ? v.no.replaceWith(no) : lista.insertBefore(no, lista.children[i] ?? null)
      if (foco) no.querySelector(foco.toLowerCase())?.focus()
    }
  })
  const vazio = $('#vazio')
  vazio.hidden = itens.length > 0
  vazio.textContent = { '': estado.destinos.length ? 'Nenhum aviso ainda. Mande um para ver o caminho dele.' : 'Cadastre um destino e mande um aviso para ver o caminho dele.',
    pendente: 'Nada esperando.', entregue: 'Nenhum aviso entregue ainda.', desistiu: 'Nenhum aviso ficou sem chegar.' }[estado.filtro]
}

function mostrarDestinos() {
  $('#destinos').replaceChildren(...estado.destinos.map(d => {
    const erro = el('p', { className: 'erro' })
    const acao = (texto, f) => el('button', { type: 'button', className: 'discreto', onclick: () => tentar(erro, f) }, texto)
    return el('li', {},
      el('strong', {}, d.descricao || new URL(d.url).host), el('p', { className: 'para' }, d.url),
      el('p', { className: 'para' }, d.eventos.length ? 'Recebe ' + d.eventos.join(', ') : 'Recebe todos os avisos'),
      !d.ativo ? el('p', { className: 'problema' }, 'Pausado. ' + (d.motivoPausa ?? '')) : d.falhandoDesde && el('p', { className: 'problema' }, 'Falhando desde ' + diaHora.format(new Date(d.falhandoDesde)).slice(0, -3)),
      el('div', { className: 'acoes' },
        acao(d.ativo ? 'Pausar' : 'Reativar', async () => { await api('PATCH', 'destinos/' + d.id, { ativo: !d.ativo }); await atualizar() }),
        acao('Trocar segredo', async () => {
          if (!confirm('Trocar o segredo deste destino? O atual vale por mais 24 horas.')) return
          mostrarSegredo((await api('POST', `destinos/${d.id}/segredo`)).segredo, 'O segredo anterior continua valendo por 24 horas, para dar tempo de trocar.')
        }),
        acao('Apagar', async () => {
          if (!confirm(`Apagar ${d.descricao || d.url}? O histórico e os avisos que esperam por ele somem junto.`)) return
          await api('DELETE', 'destinos/' + d.id); await atualizar()
        })), erro)
  }))
}

function mostrarSituacao(r) {
  const partes = []
  if (r.pendentes) partes.push(quantos(r.pendentes, 'aviso esperando', 'avisos esperando'))
  if (r.desistencias24h) partes.push(quantos(r.desistencias24h, 'não chegou hoje', 'não chegaram hoje').replace('hoje', 'nas últimas 24 horas'))
  if (r.destinosPausados) partes.push(quantos(r.destinosPausados, 'destino pausado', 'destinos pausados'))
  const texto = (partes.length ? partes.join(', ') : 'Tudo em dia') + `. ${quantos(r.entregues24h, 'entregue', 'entregues')} em 24 horas.`
  if ($('#situacao').textContent !== texto) $('#situacao').textContent = texto
}

let marcaDestinos = '', rodada = 0
async function atualizar() {
  const minha = ++rodada
  const [resumo, destinos, entregas] = await Promise.all([api('GET', 'resumo'), api('GET', 'destinos'), api('GET', 'entregas?estado=' + estado.filtro)])
  if (minha !== rodada) return // uma atualização mais nova já saiu
  estado.destinos = destinos.itens
  const marca = JSON.stringify(destinos.itens)
  if (marca !== marcaDestinos) { marcaDestinos = marca; mostrarDestinos() }
  mostrarSituacao(resumo)
  const corte = entregas.itens.at(-1)?.id ?? 0
  mostrarEntregas([...entregas.itens, ...estado.antigas.filter(e => e.id < corte)])
  if (!estado.antigas.length) $('#mais').hidden = entregas.itens.length < 30
}

async function tentar(erro, f) {
  erro.textContent = ''
  try { await f() } catch (x) { erro.textContent = x.message }
}

function mostrarSegredo(segredo, nota = '') {
  $('#segredo output').textContent = segredo
  $('#nota').textContent = nota
  $('#copiar').textContent = 'Copiar'
  $('#segredo').showModal()
}
$('#copiar').onclick = async () => {
  try { await navigator.clipboard.writeText($('#segredo output').textContent); $('#copiar').textContent = 'Copiado' } catch { $('#copiar').textContent = 'Selecione e copie' }
}
$('#segredo').addEventListener('close', () => { $('#segredo output').textContent = '' })

for (const b of document.querySelectorAll('.filtro button')) b.onclick = () => {
  estado.filtro = b.dataset.estado; estado.antigas = []
  document.querySelectorAll('.filtro button').forEach(o => o.setAttribute('aria-pressed', o === b))
  estado.vistas.clear(); $('#lista').replaceChildren()
  ciclo()
}
$('#mais').onclick = async () => {
  const ultimo = Math.min(...estado.vistas.keys())
  const { itens } = await api('GET', `entregas?estado=${estado.filtro}&antes=${ultimo}`)
  estado.antigas.push(...itens)
  $('#mais').hidden = itens.length < 30
  await atualizar()
}

$('#novo form').onsubmit = ev => {
  ev.preventDefault()
  const f = ev.target, v = Object.fromEntries(new FormData(f))
  tentar(f.querySelector('.erro'), async () => {
    const d = await api('POST', 'destinos', { url: v.url.trim(), descricao: v.descricao.trim(), eventos: v.eventos.split(/[\s,]+/).filter(Boolean) })
    f.reset(); $('#novo').open = false
    mostrarSegredo(d.segredo)
    await atualizar()
  })
}
$('#teste').onsubmit = ev => {
  ev.preventDefault()
  const f = ev.target, v = Object.fromEntries(new FormData(f))
  tentar(f.querySelector('.erro'), async () => {
    try { JSON.parse(v.dados) } catch { throw new Error('Os dados não são um JSON válido.') }
    const r = await api('POST', 'eventos', `{"tipo": ${JSON.stringify(v.tipo.trim())}, "dados": ${v.dados}}`)
    await atualizar()
    if (!r.entregas) throw new Error('Aviso guardado, mas nenhum destino recebe este tipo.')
  })
}

function sair() {
  chave = null; sessionStorage.removeItem('chave')
  $('main').hidden = $('#sair').hidden = true; $('#entrada').hidden = false; $('#situacao').textContent = ''
  $('#chave').focus()
}
$('#sair').onclick = sair
$('#entrada').onsubmit = ev => {
  ev.preventDefault()
  chave = $('#chave').value
  tentar($('#entrada .erro'), async () => { await api('GET', 'resumo'); sessionStorage.setItem('chave', chave); $('#chave').value = ''; entrar() })
}

let relogio
async function ciclo() {
  clearTimeout(relogio)
  if (!chave) return
  if (!document.hidden) try { await atualizar() } catch (x) { if (chave) $('#situacao').textContent = x.message }
  clearTimeout(relogio)
  relogio = setTimeout(ciclo, 2000)
}
function entrar() {
  $('#entrada').hidden = true; $('main').hidden = $('#sair').hidden = false
  ciclo()
}
document.addEventListener('visibilitychange', () => { if (!document.hidden) ciclo() })
setInterval(() => { for (const p of document.querySelectorAll('.fim[data-id]')) { const v = estado.vistas.get(+p.dataset.id); if (v) p.textContent = fim(v.e) } }, 1000)
chave ? entrar() : sair()
