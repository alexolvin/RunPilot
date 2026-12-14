// Package wol — пробуждение машины Wake-on-LAN (magic packet): UDP-пакет
// 6×0xFF + 16 повторов MAC на порт 9. Пакет отправляется с координатора —
// единственного всегда включённого узла; машина-цель выключена и сама
// пакет не отправит, а Tailscale-адресация не даёт L2-доступа к её NIC.
package wol

import (
	"fmt"
	"net"
	"strconv"
)

// Send — magic packet на dst:wolPort (best-effort: ошибка transport'а
// возвращается вызывающему, который решает — логировать или повторить).
func Send(dst, mac string) error { return send(dst, mac, wolPort) }

// Dest — получатель magic packet: настроенный адрес (wake_dest — broadcast
// сегмента, unicast или проброшенный роутером порт) либо Broadcast.
func Dest(configured string) string {
	if configured != "" {
		return configured
	}
	return Broadcast
}

// send — сборка и отправка пакета; port отделим для теста (нельзя bind :9
// без root).
func send(dst, mac string, port int) error {
	hw, err := net.ParseMAC(mac)
	if err != nil {
		return fmt.Errorf("wol: mac %q: %w", mac, err)
	}
	addr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(dst, strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("wol: адрес %q: %w", dst, err)
	}
	conn, err := net.DialUDP("udp", nil, addr)
	if err != nil {
		return fmt.Errorf("wol: dial %s: %w", dst, err)
	}
	defer conn.Close()
	pkt := make([]byte, wolSyncBytes+wolMACRepeats*len(hw))
	for i := range pkt[:wolSyncBytes] {
		pkt[i] = wolSyncByte
	}
	for i := range wolMACRepeats {
		copy(pkt[wolSyncBytes+i*len(hw):], hw)
	}
	if _, err := conn.Write(pkt); err != nil {
		return fmt.Errorf("wol: запись на %s: %w", dst, err)
	}
	return nil
}
