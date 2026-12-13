package configuration

type ApiConfig struct {
	Enabled bool   `json:"enabled"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
	// MaxStreamClients is the maximum number of clients of the event stream (GET /stream/) at the same time. Each
	// one can hold up to 8 MiB of history while it reads its first events.
	MaxStreamClients int `json:"maxStreamClients"`
}
