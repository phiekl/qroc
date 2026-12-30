// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.net.InetAddress

class RelayTest {
    @Test
    fun parsesHostsAndAddresses() {
        val expected = mapOf(
            "relay.example" to Relay("relay.example", 9009),
            " relay.example:1234\n" to Relay("relay.example", 1234),
            "192.0.2.1" to Relay("192.0.2.1", 9009),
            "192.0.2.1:1234" to Relay("192.0.2.1", 1234),
            "2001:db8::1" to Relay("2001:db8::1", 9009),
            "[2001:db8::1]" to Relay("2001:db8::1", 9009),
            "[2001:db8::1]:1234" to Relay("2001:db8::1", 1234),
        )
        for ((text, relay) in expected) {
            assertEquals(text, relay, Relay.parse(text))
            assertEquals(text, relay, Relay.parse(relay.toString()))
        }
    }

    @Test
    fun rejectsAnythingElse() {
        val invalid = listOf(
            "", " ", ":9009", "relay.example:", "relay.example:0", "relay.example:65536",
            "relay.example:port", "relay example", "http://relay.example", "user@relay.example",
            "[2001:db8::1", "[]:9009",
        )
        for (text in invalid) assertNull(text, Relay.parse(text))
    }

    @Test
    fun picksOneAddressOfEachKind() {
        val addresses = listOf("2001:db8::1", "192.0.2.1", "2001:db8::2", "192.0.2.2")
            .map(InetAddress::getByName)
        val relay = Relay("relay.example", 1234)
        assertEquals(
            listOf("192.0.2.1:1234", "[2001:db8:0:0:0:0:0:1]:1234"),
            relay.endpoints(addresses),
        )
        assertEquals(listOf("192.0.2.1:1234"), relay.endpoints(addresses.subList(1, 2)))
    }

    @Test
    fun knowsLocalAddresses() {
        val local = listOf(
            "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.0.1", "100.64.0.1", "fe80::1", "fd00::1",
        )
        val others = listOf("127.0.0.1", "192.0.2.1", "172.32.0.1", "100.128.0.1", "::1", "2001:db8::1")
        for (address in local) assertTrue(address, isLocal(InetAddress.getByName(address)))
        for (address in others) assertFalse(address, isLocal(InetAddress.getByName(address)))
        val private = local + listOf("127.0.0.1", "0.0.0.0", "224.0.0.1", "::1", "::", "ff02::1")
        for (address in private) assertFalse(address, isPublic(InetAddress.getByName(address)))
        for (address in listOf("192.0.2.1", "172.32.0.1", "2001:db8::1", "::ffff:192.0.2.1")) {
            assertTrue(address, isPublic(InetAddress.getByName(address)))
        }
        assertFalse(isPublic(InetAddress.getByName("::ffff:127.0.0.1")))
    }
}
