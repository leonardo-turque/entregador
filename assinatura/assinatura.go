// Package assinatura assina e confere webhooks no formato Standard Webhooks
// (https://www.standardwebhooks.com). Quem recebe avisos em Go pode importá-lo.
package assinatura

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	CabecalhoID         = "webhook-id"
	CabecalhoHorario    = "webhook-timestamp"
	CabecalhoAssinatura = "webhook-signature"

	prefixoSegredo = "whsec_"
	// Tolerancia é a diferença máxima aceita entre o horário do aviso e o de quem recebe.
	// Sem ela, um aviso capturado poderia ser reenviado para sempre.
	Tolerancia = 5 * time.Minute
)

var (
	ErrSegredo    = errors.New("assinatura: segredo inválido")
	ErrCabecalhos = errors.New("assinatura: cabeçalhos ausentes ou inválidos")
	ErrHorario    = errors.New("assinatura: horário fora da tolerância")
	ErrAssinatura = errors.New("assinatura: não confere")
)

// Segredo é a chave compartilhada entre quem envia e quem recebe.
type Segredo []byte

func NovoSegredo() Segredo {
	s := make(Segredo, 32)
	rand.Read(s) // nunca falha desde o Go 1.24
	return s
}

func LerSegredo(texto string) (Segredo, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(texto, prefixoSegredo))
	if err != nil || len(b) < 24 || len(b) > 64 {
		return nil, ErrSegredo
	}
	return b, nil
}

// Texto devolve o segredo como ele é mostrado e guardado por quem recebe.
func (s Segredo) Texto() string { return prefixoSegredo + base64.StdEncoding.EncodeToString(s) }

// String esconde o segredo de logs e mensagens de erro.
func (s Segredo) String() string { return prefixoSegredo + "***" }

func (s Segredo) mac(id, horario string, corpo []byte) []byte {
	m := hmac.New(sha256.New, s)
	m.Write([]byte(id + "." + horario + "."))
	m.Write(corpo)
	return m.Sum(nil)
}

// Assinar preenche os cabeçalhos. Durante a troca de segredo, passe o novo e o antigo:
// vão as duas assinaturas e quem recebe aceita qualquer uma.
func Assinar(h http.Header, id string, quando time.Time, corpo []byte, segredos ...Segredo) {
	horario := strconv.FormatInt(quando.Unix(), 10)
	partes := make([]string, len(segredos))
	for i, s := range segredos {
		partes[i] = "v1," + base64.StdEncoding.EncodeToString(s.mac(id, horario, corpo))
	}
	h.Set(CabecalhoID, id)
	h.Set(CabecalhoHorario, horario)
	h.Set(CabecalhoAssinatura, strings.Join(partes, " "))
}

// Conferir valida um aviso recebido. Use o corpo exatamente como chegou, antes de interpretar o JSON.
func Conferir(h http.Header, corpo []byte, segredo Segredo, agora time.Time) error {
	id, horario := h.Get(CabecalhoID), h.Get(CabecalhoHorario)
	seg, err := strconv.ParseInt(horario, 10, 64)
	if id == "" || err != nil {
		return ErrCabecalhos
	}
	if d := agora.Sub(time.Unix(seg, 0)); d > Tolerancia || d < -Tolerancia {
		return ErrHorario
	}
	esperada := segredo.mac(id, horario, corpo)
	for parte := range strings.FieldsSeq(h.Get(CabecalhoAssinatura)) {
		versao, valor, _ := strings.Cut(parte, ",")
		recebida, err := base64.StdEncoding.DecodeString(valor)
		if versao == "v1" && err == nil && hmac.Equal(recebida, esperada) {
			return nil
		}
	}
	return ErrAssinatura
}
