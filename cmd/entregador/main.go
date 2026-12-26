package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/leonardo-turque/entregador/internal/api"
	"github.com/leonardo-turque/entregador/internal/banco"
	"github.com/leonardo-turque/entregador/internal/cofre"
	"github.com/leonardo-turque/entregador/internal/motor"
)

func main() {
	if err := rodar(); err != nil {
		slog.Error("encerrado", "erro", err)
		os.Exit(1)
	}
}

func rodar() error {
	ctx, parar := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer parar()

	chave := os.Getenv("CHAVE_API")
	if len(chave) < 16 {
		return errors.New("defina CHAVE_API com pelo menos 16 caracteres")
	}
	segredos, err := cofre.Novo(os.Getenv("CHAVE_MESTRA"))
	if err != nil {
		return fmt.Errorf("CHAVE_MESTRA: %w", err)
	}
	cfg, guardar, err := configurar()
	if err != nil {
		return err
	}
	b, err := banco.Abrir(ctx, ambiente("BANCO_URL", "postgres://entregador:entregador@localhost:5432/entregador"))
	if err != nil {
		return err
	}
	defer b.Fechar()

	m := motor.Novo(b, segredos, cfg)
	servidor := &http.Server{Addr: ":" + ambiente("PORTA", "8080"), Handler: (&api.API{Banco: b, Cofre: segredos, Motor: m, Chave: chave, RedeInterna: cfg.RedeInterna}).Rotas(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}

	var partes sync.WaitGroup
	partes.Go(func() { m.Rodar(ctx) })
	partes.Go(func() { limpar(ctx, b, guardar) })
	falhou := make(chan error, 1)
	go func() { falhou <- servidor.ListenAndServe() }()
	slog.Info("no ar", "endereco", servidor.Addr, "simultaneas", cfg.Simultaneas, "tentativas", len(cfg.Esperas)+1)
	if cfg.RedeInterna {
		slog.Warn("destinos em rede interna estão liberados; não use assim em produção")
	}

	select {
	case err = <-falhou:
		parar()
	case <-ctx.Done():
		slog.Info("desligando: terminando as entregas em andamento")
		limite, cancelar := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancelar()
		err = servidor.Shutdown(limite)
	}
	partes.Wait()
	return err
}

func limpar(ctx context.Context, b *banco.Banco, guardar time.Duration) {
	for {
		if n, err := b.Limpar(ctx, guardar); err != nil && ctx.Err() == nil {
			slog.Error("limpeza falhou", "erro", err)
		} else if n > 0 {
			slog.Info("eventos antigos apagados", "quantos", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

func configurar() (c motor.Config, guardar time.Duration, err error) {
	var erros []error
	duracao := func(texto string) time.Duration {
		d, err := time.ParseDuration(strings.TrimSpace(texto))
		if err != nil || d <= 0 {
			erros = append(erros, fmt.Errorf("duração inválida %q (use 5s, 30m, 2h)", texto))
		}
		return d
	}
	inteiro := func(nome, padrao string) int {
		n, err := strconv.Atoi(ambiente(nome, padrao))
		if err != nil || n < 1 {
			erros = append(erros, fmt.Errorf("%s deve ser um número maior que zero", nome))
		}
		return n
	}
	// O padrão cobre pouco mais de três dias: um fim de semana inteiro com o destino fora do ar.
	for t := range strings.SplitSeq(ambiente("ESPERAS", "5s,30s,5m,30m,2h,5h,10h,14h,20h,24h"), ",") {
		c.Esperas = append(c.Esperas, duracao(t))
	}
	c.Simultaneas, c.PorDestino = inteiro("SIMULTANEAS", "256"), inteiro("POR_DESTINO", "8")
	c.TempoLimite = duracao(ambiente("TEMPO_LIMITE", "15s"))
	if c.Reserva = duracao(ambiente("RESERVA", "1m")); c.Reserva < 2*c.TempoLimite {
		erros = append(erros, errors.New("RESERVA deve ser pelo menos o dobro de TEMPO_LIMITE"))
	}
	c.Tolerancia = duracao(ambiente("TOLERANCIA", "120h"))
	c.Sondagem = time.Second
	c.RedeInterna = os.Getenv("PERMITIR_REDE_INTERNA") == "true"
	return c, duracao(ambiente("GUARDAR", "720h")), errors.Join(erros...)
}

func ambiente(nome, padrao string) string {
	if v := os.Getenv(nome); v != "" {
		return v
	}
	return padrao
}
