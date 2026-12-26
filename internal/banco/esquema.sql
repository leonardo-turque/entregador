create table destino (
    id               text        primary key,
    url              text        not null,
    descricao        text        not null default '',
    eventos          text[]      not null default '{}', -- vazio = todos; aceita "pagamento.*"
    ativo            boolean     not null default true,
    motivo_pausa     text,
    segredo          bytea       not null,              -- cifrado
    segredo_anterior bytea,                             -- vale por um dia depois da troca
    anterior_ate     timestamptz,
    falhando_desde   timestamptz,
    criado_em        timestamptz not null default now()
);

create table evento (
    id                 text        primary key,
    tipo               text        not null,
    corpo              bytea       not null,             -- os bytes exatos que são assinados, iguais em toda tentativa
    chave_idempotencia text        unique,
    resumo_pedido      bytea       not null,
    criado_em          timestamptz not null default now()
);
create index on evento (criado_em);

create table entrega (
    id            bigint      generated always as identity primary key,
    evento        text        not null references evento on delete cascade,
    destino       text        not null references destino on delete cascade,
    estado        text        not null default 'pendente' check (estado in ('pendente', 'entregue', 'desistiu')),
    tentativas    int         not null default 0,        -- só cresce: também identifica quem reservou
    ciclo_desde   int         not null default 0,        -- tentativas feitas antes da última repetição manual
    proxima_em    timestamptz not null default now(),
    reservada_ate timestamptz,
    concluida_em  timestamptz,
    unique (evento, destino)
);
-- A fila. O índice só contém o que falta entregar, então não cresce com o histórico.
create index entrega_fila on entrega (destino, proxima_em) where estado = 'pendente';
create index on entrega (concluida_em) where estado <> 'pendente';
create index on entrega (destino, id);
create index on entrega (id) where estado = 'desistiu';

create table tentativa (
    entrega    bigint      not null references entrega on delete cascade,
    numero     int         not null,
    feita_em   timestamptz not null default now(),
    duracao_ms int         not null,
    codigo     int,
    erro       text,
    resposta   text,
    primary key (entrega, numero)
);
