// Package motor tira entregas da fila e as leva aos destinos.
package motor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/leonardo-turque/entregador/assinatura"
	"github.com/leonardo-turque/entregador/internal/banco"
	"github.com/leonardo-turque/entregador/internal/cofre"
	"github.com/leonardo-turque/entregador/internal/rede"
)

type Config struct {
	Simultaneas int             // entregas ao mesmo tempo neste processo
	PorDestino  int             // e para um mesmo destino
	Esperas     []time.Duration // antes de cada nova tentativa; acabou a lista, desiste
	TempoLimite time.Duration   // para o destino responder
	Reserva     time.Duration   // prazo para concluir; vencido, outro processo assume. Pelo menos o dobro de TempoLimite
	Tolerancia  time.Duration   // falhando sem parar por mais que isso, o destino é pausado
	Sondagem    time.Duration   // de quanto em quanto tempo procura novas tentativas vencidas
	RedeInterna bool            // permite destinos internos (só para desenvolvimento)
}

const maiorEspera = 24 * time.Hour

type Motor struct {
	banco   *banco.Banco
	cofre   *cofre.Cofre
	http    *http.Client
	config  Config
	acordar chan struct{}
	Medidas Medidas

	mu       sync.Mutex
	emVoo    int
	destinos map[string]*lotacao
}

type lotacao struct {
	reservadas int
	vagas      chan struct{}
}

func Novo(b *banco.Banco, c *cofre.Cofre, cfg Config) *Motor {
	return &Motor{banco: b, cofre: c, config: cfg, http: rede.NovoCliente(cfg.TempoLimite, cfg.RedeInterna),
		acordar: make(chan struct{}, 1), destinos: map[string]*lotacao{}}
}

// Rodar trabalha até o contexto acabar e só volta quando as entregas em andamento terminam.
func (m *Motor) Rodar(ctx context.Context) {
	var tarefas sync.WaitGroup
	defer tarefas.Wait()
	for ctx.Err() == nil {
		livres, ocupados := m.situacao()
		var lote []banco.Tarefa
		if livres > 0 {
			var err error
			lote, err = m.banco.Reservar(ctx, livres, m.config.PorDestino, ocupados, m.config.Reserva)
			if err != nil && ctx.Err() == nil {
				slog.Error("não foi possível ler a fila", "erro", err)
			}
		}
		if len(lote) == 0 {
			select {
			case <-ctx.Done():
			case <-m.acordar:
			case <-time.After(m.config.Sondagem):
			}
			continue
		}
		reservadaEm := time.Now()
		for _, t := range lote {
			vagas := m.entrar(t.Destino)
			tarefas.Go(func() {
				defer m.sair(t.Destino)
				m.cuidar(ctx, t, vagas, reservadaEm)
			})
		}
	}
}

// Acordar pede uma nova olhada na fila. Nunca bloqueia: um pedido pendente já basta.
func (m *Motor) Acordar() {
	select {
	case m.acordar <- struct{}{}:
	default:
	}
}

func (m *Motor) situacao() (livres int, ocupados []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, l := range m.destinos {
		if l.reservadas >= m.config.PorDestino {
			ocupados = append(ocupados, id)
		}
	}
	return m.config.Simultaneas - m.emVoo, ocupados
}

func (m *Motor) entrar(destino string) chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.destinos[destino]
	if l == nil {
		l = &lotacao{vagas: make(chan struct{}, m.config.PorDestino)}
		m.destinos[destino] = l
	}
	l.reservadas++
	m.emVoo++
	return l.vagas
}

func (m *Motor) sair(destino string) {
	m.mu.Lock()
	m.emVoo--
	if l := m.destinos[destino]; l.reservadas == 1 {
		delete(m.destinos, destino)
	} else {
		l.reservadas--
	}
	m.mu.Unlock()
	m.Acordar()
}

func (m *Motor) cuidar(ctx context.Context, t banco.Tarefa, vagas chan struct{}, reservadaEm time.Time) {
	// Daqui em diante, desligar o programa não interrompe: uma entrega começada termina e é registrada.
	firme := context.WithoutCancel(ctx)
	select {
	case vagas <- struct{}{}:
		defer func() { <-vagas }()
	case <-ctx.Done():
		m.gravar(func() error { return m.banco.Devolver(firme, t) })
		return
	}
	if time.Since(reservadaEm) > m.config.Reserva/2 {
		m.gravar(func() error { return m.banco.Devolver(firme, t) })
		return // esperou demais pela vaga; a reserva venceria no meio do envio
	}
	r := m.tentar(firme, t)
	m.Medidas.contar(r)
	m.gravar(func() error {
		pausado, err := m.banco.Concluir(firme, t, r, m.config.Tolerancia)
		if pausado {
			slog.Warn("destino pausado", "destino", t.Destino, "codigo", r.Codigo)
		}
		return err
	})
}

// gravar insiste um pouco se o banco falhar. Se não der, a reserva vence e o aviso é enviado de novo:
// a promessa é entregar ao menos uma vez, com o mesmo webhook-id, para o destino descartar o repetido.
func (m *Motor) gravar(f func() error) {
	for i := range 4 {
		err := f()
		if err == nil {
			return
		}
		slog.Error("resultado não gravado", "tentativa", i+1, "erro", err)
		time.Sleep(time.Duration(1<<i) * 250 * time.Millisecond)
	}
}

func (m *Motor) tentar(ctx context.Context, t banco.Tarefa) banco.Resultado {
	pedido, err := http.NewRequestWithContext(ctx, http.MethodPost, t.URL, bytes.NewReader(t.Corpo))
	if err != nil {
		return banco.Resultado{Desfecho: banco.Desistir, Erro: "Endereço inválido"}
	}
	var segredos []assinatura.Segredo
	for _, cifrado := range [][]byte{t.Segredo, t.SegredoAnterior} {
		if cifrado == nil {
			continue
		}
		s, err := m.cofre.Abrir(t.Destino, cifrado)
		if err != nil {
			slog.Error("segredo não abre: a CHAVE_MESTRA mudou?", "destino", t.Destino)
			return m.falha(t, banco.Resultado{Erro: "Não foi possível assinar o aviso"}, 0)
		}
		segredos = append(segredos, s)
	}
	assinatura.Assinar(pedido.Header, t.Evento, time.Now(), t.Corpo, segredos...)
	pedido.Header.Set("Content-Type", "application/json")
	pedido.Header.Set("User-Agent", "Entregador/1.0")

	inicio := time.Now()
	resposta, err := m.http.Do(pedido)
	if err != nil {
		return m.falha(t, banco.Resultado{Duracao: time.Since(inicio), Erro: m.explicar(err)}, 0)
	}
	defer resposta.Body.Close()
	trecho, _ := io.ReadAll(io.LimitReader(resposta.Body, 1<<10))
	io.Copy(io.Discard, io.LimitReader(resposta.Body, 64<<10)) // esvaziar permite reaproveitar a conexão
	r := banco.Resultado{Duracao: time.Since(inicio), Codigo: resposta.StatusCode,
		Resposta: strings.ReplaceAll(strings.ToValidUTF8(string(trecho), ""), "\x00", "")}
	switch {
	case r.Codigo >= 200 && r.Codigo < 300:
		return r // Entregue
	case r.Codigo == http.StatusGone:
		r.Desfecho, r.Encerrado = banco.Desistir, true
		return r
	case r.Codigo >= 300 && r.Codigo < 400:
		r.Erro = "O destino redirecionou. Atualize o endereço cadastrado"
	}
	return m.falha(t, r, esperaPedida(resposta.Header.Get("Retry-After"), time.Now()))
}

func (m *Motor) falha(t banco.Tarefa, r banco.Resultado, pedida time.Duration) banco.Resultado {
	if t.NoCiclo > len(m.config.Esperas) {
		r.Desfecho = banco.Desistir
		return r
	}
	r.Desfecho = banco.TentarDeNovo
	// A variação de 20% evita que mil avisos que falharam juntos voltem todos no mesmo segundo.
	espera := time.Duration(float64(m.config.Esperas[t.NoCiclo-1]) * (0.8 + 0.4*rand.Float64()))
	r.Esperar = min(max(espera, pedida), maiorEspera)
	return r
}

func esperaPedida(cabecalho string, agora time.Time) time.Duration {
	if s, err := strconv.Atoi(cabecalho); err == nil && s > 0 {
		return time.Duration(min(s, int(maiorEspera/time.Second))) * time.Second
	}
	if quando, err := http.ParseTime(cabecalho); err == nil {
		return max(0, quando.Sub(agora))
	}
	return 0
}

func (m *Motor) explicar(err error) string {
	var dns *net.DNSError
	var rederr net.Error
	switch {
	case errors.Is(err, rede.ErrEnderecoInterno):
		return "Bloqueado: o endereço aponta para uma rede interna"
	case errors.As(err, &dns):
		return "O domínio não foi encontrado"
	case errors.As(err, &rederr) && rederr.Timeout():
		return fmt.Sprintf("Sem resposta em %s", m.config.TempoLimite)
	case strings.Contains(err.Error(), "connection refused"):
		return "Ninguém atendeu neste endereço"
	case strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "x509:"):
		return "O certificado HTTPS do destino é inválido"
	}
	return "A conexão caiu"
}
