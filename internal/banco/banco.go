// Package banco guarda destinos, eventos e a fila de entregas no Postgres.
package banco

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed esquema.sql
var esquema string

// Em ordem; para mudar o banco, acrescente um item, nunca edite um já publicado.
var migracoes = []string{esquema}

type Banco struct{ pool *pgxpool.Pool }

func Abrir(ctx context.Context, url string) (*Banco, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	b := &Banco{pool}
	if err := b.migrar(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("migrar banco: %w", err)
	}
	return b, nil
}

func (b *Banco) Fechar()                            { b.pool.Close() }
func (b *Banco) Pool() *pgxpool.Pool                { return b.pool }
func (b *Banco) Responde(ctx context.Context) error { return b.pool.Ping(ctx) }

func (b *Banco) migrar(ctx context.Context) error {
	return pgx.BeginFunc(ctx, b.pool, func(tx pgx.Tx) error {
		// Duas instâncias subindo juntas: a segunda espera a primeira terminar.
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(7310215); create table if not exists versao (numero int primary key)`, pgx.QueryExecModeSimpleProtocol); err != nil {
			return err
		}
		var atual int
		if err := tx.QueryRow(ctx, `select coalesce(max(numero), 0) from versao`).Scan(&atual); err != nil {
			return err
		}
		for i := atual; i < len(migracoes); i++ {
			if _, err := tx.Exec(ctx, migracoes[i], pgx.QueryExecModeSimpleProtocol); err != nil {
				return fmt.Errorf("versão %d: %w", i+1, err)
			}
			if _, err := tx.Exec(ctx, `insert into versao values ($1)`, i+1); err != nil {
				return err
			}
		}
		return nil
	})
}
