// Package cofre cifra os segredos dos destinos antes de irem para o banco.
package cofre

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
)

type Cofre struct{ aead cipher.AEAD }

// Novo recebe 32 bytes em base64 (gere com: openssl rand -base64 32).
func Novo(chave string) (*Cofre, error) {
	b, err := base64.StdEncoding.DecodeString(chave)
	if err != nil || len(b) != 32 {
		return nil, errors.New("a chave mestra precisa ter 32 bytes em base64 (gere com: openssl rand -base64 32)")
	}
	bloco, err := aes.NewCipher(b)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(bloco)
	return &Cofre{aead}, err
}

// Fechar cifra o valor e o prende ao dono: copiado para outra linha do banco, ele não abre.
func (c *Cofre) Fechar(dono string, valor []byte) []byte {
	return c.aead.Seal(nil, nil, valor, []byte(dono))
}

func (c *Cofre) Abrir(dono string, cifrado []byte) ([]byte, error) {
	return c.aead.Open(nil, nil, cifrado, []byte(dono))
}

// NovoID gera um identificador impossível de adivinhar, com um prefixo que diz o que ele é.
func NovoID(prefixo string) string { return prefixo + "_" + rand.Text() }
