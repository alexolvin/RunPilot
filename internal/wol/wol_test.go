package wol

import (
	"bytes"
	"net"
	"testing"
)

// TestSendMagicPacket — формат пакета: 6×0xFF + 16 повторов MAC, UDP.
func TestSendMagicPacket(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	addr := pc.LocalAddr().(*net.UDPAddr)

	const mac = "d4:5d:64:57:15:10"
	if err := send("127.0.0.1", mac, addr.Port); err != nil {
		t.Fatalf("send: %v", err)
	}
	buf := make([]byte, 256)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if n != wolSyncBytes+wolMACRepeats*6 {
		t.Fatalf("длина пакета = %d, хочу %d", n, wolSyncBytes+wolMACRepeats*6)
	}
	for i := range wolSyncBytes {
		if buf[i] != wolSyncByte {
			t.Fatalf("байт %d = %#x, хочу %#x", i, buf[i], wolSyncByte)
		}
	}
	macBytes, err := net.ParseMAC(mac)
	if err != nil {
		t.Fatal(err)
	}
	for i := range wolMACRepeats {
		got := buf[wolSyncBytes+i*6 : wolSyncBytes+(i+1)*6]
		if !bytes.Equal(got, macBytes) {
			t.Fatalf("повтор %d: %x, хочу %x", i, got, macBytes)
		}
	}
	t.Logf("WOL PASS: пакет %d байт (6×FF + 16×%s)", n, mac)
}

// TestSendBadMAC — некорректный MAC отклоняется до отправки.
func TestSendBadMAC(t *testing.T) {
	err := send("127.0.0.1:9", "не-mac", 9)
	if err == nil {
		t.Fatal("ожидали ошибку на некорректном MAC")
	}
	t.Logf("WOL BAD-MAC PASS: %v", err)
}

// TestSendBadAddr — некорректный адрес-получатель отклоняется.
func TestSendBadAddr(t *testing.T) {
	err := send("256.256.256.256", "d4:5d:64:57:15:10", 9)
	if err == nil {
		t.Fatal("ожидали ошибку на некорректном адресе")
	}
	t.Logf("WOL BAD-ADDR PASS: %v", err)
}

// TestDest — wake_dest пуст → Broadcast; задан → как задан.
func TestDest(t *testing.T) {
	if got := Dest(""); got != Broadcast {
		t.Fatalf("Dest(\"\") = %q, хочу %q", got, Broadcast)
	}
	const custom = "192.168.0.255"
	if got := Dest(custom); got != custom {
		t.Fatalf("Dest(%q) = %q", custom, got)
	}
}
