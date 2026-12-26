# Entregador

Entrega webhooks sem perder nenhum. Seu sistema avisa uma vez; o Entregador guarda, assina, envia e tenta de novo até chegar.

"Pagamento aprovado" precisa chegar à loja mesmo que o site dela esteja fora do ar naquela hora. Fazer isso dentro do próprio sistema quase sempre acaba em aviso perdido, em aviso repetido ou em um destino lento travando os outros. O Entregador é um programa em Go que usa só o Postgres, sem Redis nem fila à parte.

## Ver funcionando

```bash
docker compose --env-file .env.demo --profile demo up --build
```

Abra http://localhost:8080 e entre com `chave-de-demonstracao`. Já há três destinos: um que sempre responde, um que falha duas vezes e um que nunca funciona. Mande um aviso e acompanhe os carimbos.

## Usar de verdade

```bash
cp .env.exemplo .env   # preencha as duas chaves
docker compose up -d --build
```

Cadastre quem recebe. O segredo só aparece nesta resposta:

```bash
curl localhost:8080/v1/destinos -H "Authorization: Bearer $CHAVE_API" \
  -d '{"url": "https://sualoja.com/avisos", "descricao": "Loja", "eventos": ["pagamento.*"]}'
```

E avise:

```bash
curl localhost:8080/v1/eventos -H "Authorization: Bearer $CHAVE_API" -H "Idempotency-Key: pedido-1042-aprovado" \
  -d '{"tipo": "pagamento.aprovado", "dados": {"pedido": 1042}}'
```

A resposta `202` significa que o aviso está gravado no banco. Se a conexão cair antes dela, repita com a mesma `Idempotency-Key`: o aviso não é duplicado.

O acesso é por uma chave única, então deixe a porta atrás de HTTPS e só para os seus sistemas.

## Receber

O destino recebe um `POST` no formato [Standard Webhooks](https://www.standardwebhooks.com), que tem bibliotecas prontas em várias linguagens:

```
webhook-id: msg_ITYGJXGQWJIDEPQGWRN75LG2S7
webhook-timestamp: 1798314437
webhook-signature: v1,K5oZfzN95Z9UVu1EsfQmfVNQhnkZ2pj9o9NDN/H/pI4=

{"type":"pagamento.aprovado","timestamp":"2026-12-26T19:47:17.864Z","data":{"pedido":1042}}
```

Em Go, use o pacote deste repositório:

```go
err := assinatura.Conferir(r.Header, corpo, segredo, time.Now())
```

Quem recebe precisa de três cuidados, todos no [destino de exemplo](cmd/destino-de-teste/main.go):

1. Conferir a assinatura no corpo cru, antes de interpretar o JSON.
2. Responder `2xx` rápido e deixar o trabalho demorado para depois.
3. Guardar o `webhook-id` e ignorar repetidos, porque o mesmo aviso pode chegar mais de uma vez.

## API

| | |
|---|---|
| `POST /v1/eventos` | Manda um aviso a todos os destinos interessados |
| `POST /v1/destinos`, `GET /v1/destinos` | Cadastra e lista |
| `PATCH /v1/destinos/{id}` | Muda `url`, `descricao`, `eventos` ou `ativo` |
| `DELETE /v1/destinos/{id}` | Apaga o destino e o histórico dele |
| `POST /v1/destinos/{id}/segredo` | Troca o segredo; o antigo vale por mais 24 horas |
| `GET /v1/entregas?estado=&destino=&antes=` | Lista entregas e tentativas, 30 por vez |
| `GET /v1/entregas/{id}` | Uma entrega, com o conteúdo enviado |
| `POST /v1/entregas/{id}/repetir` | Envia de novo |
| `GET /v1/resumo`, `GET /metrics` | Situação da fila, em JSON e para Prometheus |
| `GET /saude` | Diz se o banco responde; não pede chave |

| Variável | Padrão | |
|---|---|---|
| `CHAVE_API` | | Obrigatória, 16 caracteres ou mais |
| `CHAVE_MESTRA` | | Obrigatória; cifra os segredos no banco |
| `BANCO_URL`, `PORTA` | banco local, `8080` | |
| `ESPERAS` | `5s,30s,5m,30m,2h,5h,10h,14h,20h,24h` | Espera antes de cada nova tentativa |
| `TEMPO_LIMITE` | `15s` | Para o destino responder |
| `RESERVA` | `1m` | Prazo até outro processo assumir a entrega |
| `SIMULTANEAS`, `POR_DESTINO` | `256`, `8` | Entregas ao mesmo tempo, por processo |
| `TOLERANCIA` | `120h` | Falhando sem parar por mais tempo, o destino é pausado |
| `GUARDAR` | `720h` | Tempo de histórico |
| `PERMITIR_REDE_INTERNA` | `false` | Aceita `http://` e endereços internos; só para desenvolvimento |

## Como funciona

1. O evento e uma entrega por destino são gravados na mesma transação.
2. O motor reserva entregas vencidas com `FOR UPDATE SKIP LOCKED`. Vários processos dividem a fila sem se atrapalhar.
3. Cada reserva tem prazo. Se o processo morrer, a entrega volta sozinha para a fila.
4. O resultado e o registro da tentativa são gravados em um comando só.

### Decisões que valem saber

- **Pelo menos uma vez, não exatamente uma.** Se o destino recebe e o processo morre antes de anotar, o aviso vai de novo. Repetir é melhor que perder, e o `webhook-id` igual permite descartar.
- **Um destino ruim não atrasa os outros.** A reserva é feita por destino, com um limite para cada um.
- **O IP é conferido na hora de conectar.** Conferir o endereço só no cadastro não basta: o dono do domínio pode trocar o DNS depois e fazer o servidor acessar a sua rede interna.
- **`410` pausa o destino e `Retry-After` é respeitado.** Redirecionamento conta como falha.
- **Avisos para um destino pausado ficam guardados** e saem quando ele é reativado, até o limite de `GUARDAR`.
- **As esperas variam 20%**, para avisos que falharam juntos não voltarem todos no mesmo segundo.

## Testes

```bash
docker run -d --rm --name entregador-teste -e POSTGRES_PASSWORD=teste -p 127.0.0.1:55433:5432 postgres:17
TESTE_BANCO_URL=postgres://postgres:teste@127.0.0.1:55433/postgres go test -race ./...
```

Usam Postgres e servidores HTTP de verdade. Um deles sobe dois processos, mata um com `SIGKILL` no meio de 400 entregas e confere que nenhuma se perdeu e que no máximo 8, as que estavam em andamento, chegaram duas vezes.

`MEDIR=1 go test -v -run Velocidade ./testes` mede a velocidade. Em um computador comum de 16 núcleos, com cliente, servidor, destinos e banco na mesma máquina e um milhão de entregas antigas gravadas: 620 eventos aceitos por segundo e 1.700 entregas por segundo.

## Limites

- A ordem de chegada não é garantida: uma nova tentativa pode chegar depois de um aviso mais recente. Use o `timestamp`.
- `POR_DESTINO` e `SIMULTANEAS` valem por processo. Muitos destinos lentos ao mesmo tempo podem ocupar todas as vagas; aumente `SIMULTANEAS`.
- Há uma chave só, sem usuários nem permissões separadas.
- Trocar a `CHAVE_MESTRA` exige trocar o segredo de todos os destinos.

## Licença

[Apache 2.0](LICENSE). A fonte Barlow segue a [OFL](internal/api/painel/barlow-OFL.txt).
