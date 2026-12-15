package harness

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"time"
)

type ack struct {
	OK    *bool  `json:"ok"`
	Error string `json:"error"`
}

func awaitAck(conn net.Conn, timeout time.Duration, name string) error {
	if err := conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return fmt.Errorf("%s: the shim did not acknowledge the message: %w", name, err)
	}
	var a ack
	if err := json.Unmarshal([]byte(line), &a); err != nil || a.OK == nil {
		return fmt.Errorf("%s: the shim answered %q, not an acknowledgement", name, strings.TrimSpace(line))
	}
	if !*a.OK {
		reason := a.Error
		if reason == "" {
			reason = "the harness refused it"
		}
		return fmt.Errorf("%s: %s", name, reason)
	}
	return nil
}
