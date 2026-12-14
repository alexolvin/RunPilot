// Package wol — константы (таблица R2): порт и формат magic packet WoL.
package wol

const (
	// wolPort — стандартный порт пробуждения (UDP).
	wolPort = 9

	// Broadcast — limited broadcast-адрес сегмента по умолчанию (получатель
	// magic packet, если wake_dest не задан).
	Broadcast = "255.255.255.255"

	// wolSyncByte — байт синхронизации magic packet.
	wolSyncByte = 0xFF
	// wolSyncBytes — число байт синхронизации в начале пакета.
	wolSyncBytes = 6
	// wolMACRepeats — число повторов MAC-адреса в пакете.
	wolMACRepeats = 16
)
