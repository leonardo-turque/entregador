package banco

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Tarefa é uma entrega reservada para este processo.
type Tarefa struct {
	Entrega         int64
	Numero          int // desta tentativa; serve de comprovante da reserva
	NoCiclo         int // tentativas desde o início ou desde a última repetição manual
	Evento          string
	Corpo           []byte
	Destino         string
	URL             string
	Segredo         []byte
	SegredoAnterior []byte // nulo fora do período de troca
}

type Desfecho int

const (
	Entregue Desfecho = iota
	TentarDeNovo
	Desistir
)

type Resultado struct {
	Desfecho  Desfecho
	Esperar   time.Duration // para TentarDeNovo
	Duracao   time.Duration
	Codigo    int // 0 quando não houve resposta
	Erro      string
	Resposta  string
	Encerrado bool // o destino respondeu 410: não quer mais avisos
}

// Reservar pega até limite entregas vencidas, no máximo porDestino de cada um, pulando os destinos ocupados.
// Assim um destino com um milhão de avisos parados não passa na frente dos outros.
//
// A reserva tem prazo: se o processo morrer no meio, a entrega volta sozinha para a fila.
func (b *Banco) Reservar(ctx context.Context, limite, porDestino int, ocupados []string, prazo time.Duration) ([]Tarefa, error) {
	if ocupados == nil {
		ocupados = []string{}
	}
	linhas, err := b.pool.Query(ctx, `
		with escolhidas as materialized (
		    select f.id from destino d cross join lateral (
		        select e.id, e.proxima_em from entrega e
		        where e.destino = d.id and e.estado = 'pendente' and e.proxima_em <= now()
		        order by e.proxima_em limit $2 for update skip locked) f
		    where d.ativo and d.id <> all ($3)
		    order by f.proxima_em limit $1)
		update entrega e set tentativas = e.tentativas + 1, proxima_em = now() + $4, reservada_ate = now() + $4
		from escolhidas x, evento v, destino d
		where e.id = x.id and v.id = e.evento and d.id = e.destino
		returning e.id, e.tentativas, e.tentativas - e.ciclo_desde, v.id, v.corpo, d.id, d.url, d.segredo,
		          case when d.anterior_ate > now() then d.segredo_anterior end`, limite, porDestino, ocupados, prazo)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(linhas, func(l pgx.CollectableRow) (t Tarefa, err error) {
		err = l.Scan(&t.Entrega, &t.Numero, &t.NoCiclo, &t.Evento, &t.Corpo, &t.Destino, &t.URL, &t.Segredo, &t.SegredoAnterior)
		return
	})
}

// Concluir registra a tentativa e decide o futuro da entrega, tudo em um comando só.
// Se a reserva venceu e outro processo assumiu, o número não bate e nada é gravado.
//
// Devolve verdadeiro se o destino foi pausado: por pedir (410) ou por falhar sem parar há mais que tolerancia.
func (b *Banco) Concluir(ctx context.Context, t Tarefa, r Resultado, tolerancia time.Duration) (pausado bool, err error) {
	estado := map[Desfecho]string{Entregue: "entregue", TentarDeNovo: "pendente", Desistir: "desistiu"}[r.Desfecho]
	err = b.pool.QueryRow(ctx, `
		with atual as (
		    update entrega set estado = $3, proxima_em = now() + $4, reservada_ate = null,
		           concluida_em = case when $3 <> 'pendente' then now() end
		    where id = $1 and tentativas = $2 and estado = 'pendente' returning id),
		registro as (
		    insert into tentativa (entrega, numero, duracao_ms, codigo, erro, resposta)
		    select id, $2, $5, nullif($6, 0), nullif($7, ''), nullif($8, '') from atual),
		recuperado as (
		    -- Só escreve quando muda algo: uma linha de destino movimentado não pode virar gargalo.
		    update destino set falhando_desde = null where id = $9 and $3 = 'entregue' and falhando_desde is not null),
		falhando as (
		    update destino set falhando_desde = coalesce(falhando_desde, now()),
		           ativo = ativo and not ($10 or coalesce(falhando_desde < now() - $11::interval, false)),
		           motivo_pausa = case when not ativo then motivo_pausa when $10 then 'O destino respondeu que não quer mais avisos (410).'
		                               when falhando_desde < now() - $11::interval then 'Todas as entregas falham há dias.' end
		    where id = $9 and $3 <> 'entregue' and exists (select 1 from atual)
		      and (falhando_desde is null or $10 or falhando_desde < now() - $11::interval)
		    returning ativo)
		select exists (select 1 from falhando where not ativo)`,
		t.Entrega, t.Numero, estado, r.Esperar, r.Duracao.Milliseconds(), r.Codigo, r.Erro, r.Resposta, t.Destino, r.Encerrado, tolerancia).Scan(&pausado)
	return
}

// Devolver desfaz a reserva de uma entrega que nem chegou a ser tentada.
func (b *Banco) Devolver(ctx context.Context, t Tarefa) error {
	_, err := b.pool.Exec(ctx, `update entrega set proxima_em = now(), reservada_ate = null, ciclo_desde = ciclo_desde + 1
		where id = $1 and tentativas = $2 and estado = 'pendente'`, t.Entrega, t.Numero)
	return err
}

// Limpar apaga eventos antigos, aos poucos para não travar o banco. O que ainda vai ser entregue fica;
// o que espera um destino pausado não, senão um destino abandonado acumularia avisos para sempre.
func (b *Banco) Limpar(ctx context.Context, guardar time.Duration) (total int64, err error) {
	for {
		r, err := b.pool.Exec(ctx, `delete from evento where id in (
			select v.id from evento v where v.criado_em < now() - $1::interval
			and not exists (select 1 from entrega e join destino d on d.id = e.destino
			                where e.evento = v.id and e.estado = 'pendente' and d.ativo) limit 1000)`, guardar)
		if err != nil || r.RowsAffected() == 0 {
			return total, err
		}
		total += r.RowsAffected()
	}
}
