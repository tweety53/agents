// Package config resolves flowd's daemon configuration, the address it binds
// and the database it connects to, from the environment. The address must be
// loopback-only: any other interface is refused at startup.
package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
)

// Defaults, applied when the corresponding environment variable is unset.
// DefaultDSN names the flow-postgres compose stack (stats/docker-compose.yml),
// on host port 5433.
const (
	DefaultHost = "127.0.0.1"
	DefaultPort = 4173
	DefaultDSN  = "postgres://flow:flow@localhost:5433/flow?sslmode=disable"
)

// Config is flowd's resolved configuration.
type Config struct {
	Host string
	Port int
	DSN  string
}

// ErrNonLoopbackHost is returned by Validate when Host is not a loopback
// address.
var ErrNonLoopbackHost = errors.New("config: host must be a loopback address (127.0.0.1 or ::1)")

// ErrInvalidPort is returned by FromEnv when FLOWD_PORT is not an integer: a
// discarded parse failure would start the daemon on DefaultPort undiagnosed.
var ErrInvalidPort = errors.New("config: FLOWD_PORT must be a valid integer port")

// FromEnv resolves Config from FLOWD_HOST, FLOWD_PORT and FLOWD_DSN, falling
// back to the defaults above for anything unset. It does not check Host for
// loopback: callers must call Validate (api.New does).
func FromEnv() (Config, error) {
	cfg := Config{Host: DefaultHost, Port: DefaultPort, DSN: DefaultDSN}
	if v := os.Getenv("FLOWD_HOST"); v != "" {
		cfg.Host = v
	}
	if v := os.Getenv("FLOWD_PORT"); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil {
			return Config{}, fmt.Errorf("%w: %q", ErrInvalidPort, v)
		}
		cfg.Port = p
	}
	if v := os.Getenv("FLOWD_DSN"); v != "" {
		cfg.DSN = v
	}
	return cfg, nil
}

// Validate refuses a Config whose Host is not a loopback IP address; call it
// before opening a listener. A name like "localhost" is refused too: resolving
// it depends on /etc/hosts or DNS.
func (c Config) Validate() error {
	ip := net.ParseIP(c.Host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%w: %q", ErrNonLoopbackHost, c.Host)
	}
	return nil
}

// Addr returns the host:port string to bind, suitable for net.Listen.
func (c Config) Addr() string {
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}
