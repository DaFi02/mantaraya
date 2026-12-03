package llm

import "testing"

func TestNewRequiresBaseURLAndModel(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		apiKey  string
		model   string
		wantErr bool
	}{
		{
			name:    "complete",
			baseURL: "https://llm.example.test/v1",
			apiKey:  "secret-key",
			model:   "gpt-4o-mini",
		},
		{
			name:    "missing base url",
			baseURL: "",
			apiKey:  "secret-key",
			model:   "gpt-4o-mini",
			wantErr: true,
		},
		{
			name:    "blank base url",
			baseURL: "   ",
			apiKey:  "secret-key",
			model:   "gpt-4o-mini",
			wantErr: true,
		},
		{
			name:    "missing model",
			baseURL: "https://llm.example.test/v1",
			apiKey:  "secret-key",
			model:   "",
			wantErr: true,
		},
		{
			name:    "api key is optional for local servers",
			baseURL: "http://127.0.0.1:8080/v1",
			apiKey:  "",
			model:   "local-model",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := New(tt.baseURL, tt.apiKey, tt.model)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("New() error = nil, want non-nil")
				}
				if client != nil {
					t.Fatalf("New() client = %#v, want nil on error", client)
				}
				return
			}
			if err != nil {
				t.Fatalf("New() error = %v, want nil", err)
			}
			if client == nil {
				t.Fatalf("New() client = nil, want non-nil")
			}
		})
	}
}
