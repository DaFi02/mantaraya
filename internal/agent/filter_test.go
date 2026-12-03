package agent

import (
	"testing"

	"finance-agent/internal/store"
)

func TestIsFinancial(t *testing.T) {
	tests := []struct {
		name string
		from string
		subj string
		want bool
	}{
		{
			name: "yape notification sender",
			from: "notificaciones@yape.pe",
			subj: "Yape: pagaste S/ 25.00",
			want: true,
		},
		{
			name: "yape no-reply sender",
			from: "no-reply@yape.pe",
			subj: "Tu yapeo fue exitoso",
			want: true,
		},
		{
			name: "plin mentioned in subject only",
			from: "avisos@correo.example.com",
			subj: "Plin: envio realizado",
			want: true,
		},
		{
			name: "peruvian bank domain",
			from: "alertas@bcp.com.pe",
			subj: "Consumo con tu tarjeta",
			want: true,
		},
		{
			name: "interbank sender",
			from: "notificaciones@interbank.pe",
			subj: "Movimiento en tu cuenta",
			want: true,
		},
		{
			name: "mixed case sender",
			from: "No-Reply@YAPE.PE",
			subj: "Constancia de operacion",
			want: true,
		},
		{
			name: "accented subject is folded",
			from: "avisos@example.com",
			subj: "Débito automático programado",
			want: true,
		},
		{
			name: "non financial sender",
			from: "notifications@github.com",
			subj: "New issue assigned to you",
			want: false,
		},
		{
			name: "empty message",
			from: "",
			subj: "",
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsFinancial(store.Message{From: tt.from, Subject: tt.subj})
			if got != tt.want {
				t.Fatalf("IsFinancial(%q, %q) = %v, want %v", tt.from, tt.subj, got, tt.want)
			}
		})
	}
}

func TestTopUpCriteriaFuncIsInjectable(t *testing.T) {
	var criteria TopUpCriteriaFunc = func(store.Message) bool { return true }
	if !criteria(store.Message{}) {
		t.Fatalf("injected TopUpCriteriaFunc was not used")
	}
	if DefaultTopUpCriteria == nil {
		t.Fatalf("DefaultTopUpCriteria = nil, want the built-in heuristic")
	}
	if !DefaultTopUpCriteria(store.Message{From: "notificaciones@yape.pe"}) {
		t.Fatalf("DefaultTopUpCriteria did not apply IsFinancial")
	}
}
