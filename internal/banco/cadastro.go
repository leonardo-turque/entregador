package banco

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	ErrNaoEncontrado = errors.New("não encontrado")
	ErrChaveReusada  = errors.New("esta chave de idempotência já foi usada com outro conteúdo")
	ErrEmAndamento   = errors.New("esta entrega está sendo feita agora")
)

type Destino struct {
	ID            string     `json:"id"`
	URL           string     `json:"url"`
	Descricao     string     `json:"descricao"`
	Eventos       []string   `json:"eventos"`
	Ativo         bool       `json:"ativo"`
	MotivoPausa   *string    `json:"motivoPausa"`
	FalhandoDesde *time.Time `json:"falhandoDesde"`
	CriadoEm      time.Time  `json:"criadoEm"`
}

const colunasDestino = `id, url, descricao, eventos, ativo, motivo_pausa, falhando_desde, criado_em`

func lerDestino(l pgx.CollectableRow) (d Destino, err error) {
	err = l.Scan(&d.ID, &d.URL, &d.Descricao, &d.Eventos, &d.Ativo, &d.MotivoPausa, &d.FalhandoDesde, &d.CriadoEm)
	return
}

func (b *Banco) um(ctx context.Context, sql string, args ...any) (Destino, error) {
	linhas, err := b.pool.Query(ctx, sql, args...)
	if err != nil {
		return Destino{}, err
	}
	d, err := pgx.CollectExactlyOneRow(linhas, lerDestino)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNaoEncontrado
	}
	return d, err
}

func (b *Banco) CriarDestino(ctx context.Context, id, url, descricao string, eventos []string, segredo []byte) (Destino, error) {
	return b.um(ctx, `insert into destino (id, url, descricao, eventos, segredo) values ($1, $2, $3, $4, $5) returning `+colunasDestino,
		id, url, descricao, eventos, segredo)
}

func (b *Banco) Destinos(ctx context.Context) ([]Destino, error) {
	linhas, err := b.pool.Query(ctx, `select `+colunasDestino+` from destino order by criado_em desc limit 1000`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(linhas, lerDestino)
}

// AlterarDestino muda só o que não for nulo. Reativar limpa o histórico de falhas e solta o que ficou parado.
func (b *Banco) AlterarDestino(ctx context.Context, id string, url, descricao *string, eventos *[]string, ativo *bool) (Destino, error) {
	return b.um(ctx, `update destino set url = coalesce($2, url), descricao = coalesce($3, descricao), eventos = coalesce($4, eventos),
		ativo = coalesce($5, ativo), motivo_pausa = case when $5 is null then motivo_pausa end,
		falhando_desde = case when $5 then null else falhando_desde end
		where id = $1 returning `+colunasDestino, id, url, descricao, eventos, ativo)
}

func (b *Banco) ApagarDestino(ctx context.Context, id string) error {
	r, err := b.pool.Exec(ctx, `delete from destino where id = $1`, id)
	if err == nil && r.RowsAffected() == 0 {
		return ErrNaoEncontrado
	}
	return err
}

// TrocarSegredo mantém o antigo valendo por um tempo, para quem recebe trocar sem perder avisos.
func (b *Banco) TrocarSegredo(ctx context.Context, id string, novo []byte, convivencia time.Duration) error {
	r, err := b.pool.Exec(ctx, `update destino set segredo_anterior = segredo, anterior_ate = now() + $3, segredo = $2 where id = $1`, id, novo, convivencia)
	if err == nil && r.RowsAffected() == 0 {
		return ErrNaoEncontrado
	}
	return err
}

type EventoCriado struct {
	ID       string `json:"id"`
	Entregas int    `json:"entregas"`
	Repetido bool   `json:"repetido"`
}

// CriarEvento grava o evento e uma entrega por destino interessado na mesma transação:
// ou tudo está garantido no banco, ou quem chamou recebe um erro e pode repetir.
func (b *Banco) CriarEvento(ctx context.Context, id, tipo string, corpo []byte, chave string, resumo []byte) (e EventoCriado, err error) {
	err = pgx.BeginFunc(ctx, b.pool, func(tx pgx.Tx) error {
		r, err := tx.Exec(ctx, `insert into evento (id, tipo, corpo, chave_idempotencia, resumo_pedido) values ($1, $2, $3, nullif($4, ''), $5)
			on conflict (chave_idempotencia) do nothing`, id, tipo, corpo, chave, resumo)
		if err != nil {
			return err
		}
		if r.RowsAffected() == 0 {
			var anterior []byte
			err := tx.QueryRow(ctx, `select v.id, v.resumo_pedido, (select count(*) from entrega where evento = v.id) from evento v where chave_idempotencia = $1`, chave).
				Scan(&e.ID, &anterior, &e.Entregas)
			if err == nil && !bytes.Equal(anterior, resumo) {
				err = ErrChaveReusada
			}
			e.Repetido = true
			return err
		}
		r, err = tx.Exec(ctx, `insert into entrega (evento, destino) select $1, d.id from destino d
			where d.eventos = '{}' or $2 = any (d.eventos)
			   or exists (select 1 from unnest(d.eventos) p where p like '%.*' and starts_with($2, left(p, -1)))`, id, tipo)
		if err != nil {
			return err
		}
		e.ID, e.Entregas = id, int(r.RowsAffected())
		return nil
	})
	return
}

type Entrega struct {
	ID           int64           `json:"id"`
	Evento       string          `json:"evento"`
	Tipo         string          `json:"tipo"`
	Destino      string          `json:"destino"`
	URL          string          `json:"url"`
	Estado       string          `json:"estado"`
	CriadaEm     time.Time       `json:"criadaEm"`
	ProximaEm    *time.Time      `json:"proximaEm"`
	EmAndamento  bool            `json:"emAndamento"`
	DestinoAtivo bool            `json:"destinoAtivo"`
	Tentativas   json.RawMessage `json:"tentativas"`
	Corpo        json.RawMessage `json:"corpo,omitempty"` // só ao consultar uma entrega
}

type FiltroEntregas struct {
	ID, Antes       int64
	Estado, Destino string
	Limite          int
}

func (b *Banco) Entregas(ctx context.Context, f FiltroEntregas) ([]Entrega, error) {
	linhas, err := b.pool.Query(ctx, `
		select e.id, v.id, v.tipo, d.id, d.url, e.estado, v.criado_em, case when e.estado = 'pendente' then e.proxima_em end,
		       coalesce(e.reservada_ate > now(), false), d.ativo,
		       (select coalesce(json_agg(json_build_object('numero', t.numero, 'feitaEm', t.feita_em, 'duracaoMs', t.duracao_ms, 'codigo', t.codigo,
		                                                   'erro', t.erro, 'resposta', t.resposta) order by t.numero), '[]') from tentativa t where t.entrega = e.id),
		       case when $1::bigint <> 0 then convert_from(v.corpo, 'UTF8') end
		from entrega e join evento v on v.id = e.evento join destino d on d.id = e.destino
		where ($1::bigint = 0 or e.id = $1) and ($2::bigint = 0 or e.id < $2) and ($3 = '' or e.estado = $3) and ($4 = '' or e.destino = $4)
		order by e.id desc limit $5`, f.ID, f.Antes, f.Estado, f.Destino, f.Limite)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(linhas, func(l pgx.CollectableRow) (e Entrega, err error) {
		err = l.Scan(&e.ID, &e.Evento, &e.Tipo, &e.Destino, &e.URL, &e.Estado, &e.CriadaEm, &e.ProximaEm, &e.EmAndamento, &e.DestinoAtivo, &e.Tentativas, &e.Corpo)
		return
	})
}

// Repetir recomeça a contagem de tentativas e põe a entrega para sair agora.
func (b *Banco) Repetir(ctx context.Context, id int64) error {
	r, err := b.pool.Exec(ctx, `update entrega set estado = 'pendente', proxima_em = now(), ciclo_desde = tentativas, concluida_em = null, reservada_ate = null
		where id = $1 and (reservada_ate is null or reservada_ate < now())`, id)
	if err != nil {
		return err
	}
	if r.RowsAffected() == 0 {
		var existe bool
		if err := b.pool.QueryRow(ctx, `select exists (select 1 from entrega where id = $1)`, id).Scan(&existe); err != nil {
			return err
		}
		if existe {
			return ErrEmAndamento
		}
		return ErrNaoEncontrado
	}
	return nil
}

type Resumo struct {
	Pendentes        int     `json:"pendentes"`
	EntreguesHoje    int     `json:"entregues24h"`
	DesistenciasHoje int     `json:"desistencias24h"`
	DestinosPausados int     `json:"destinosPausados"`
	AtrasoSegundos   float64 `json:"atrasoSegundos"` // da entrega vencida há mais tempo
}

func (b *Banco) Resumo(ctx context.Context) (r Resumo, err error) {
	err = b.pool.QueryRow(ctx, `
		select (select count(*) from entrega where estado = 'pendente'),
		       (select count(*) from entrega where estado = 'entregue' and concluida_em > now() - interval '1 day'),
		       (select count(*) from entrega where estado = 'desistiu' and concluida_em > now() - interval '1 day'),
		       (select count(*) from destino where not ativo),
		       (select greatest(0, coalesce(extract(epoch from now() - min(e.proxima_em)), 0)) from entrega e join destino d on d.id = e.destino
		        where e.estado = 'pendente' and d.ativo)`).
		Scan(&r.Pendentes, &r.EntreguesHoje, &r.DesistenciasHoje, &r.DestinosPausados, &r.AtrasoSegundos)
	return
}
