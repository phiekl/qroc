// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import org.junit.Assert.assertEquals
import org.junit.Test

class PublicRelaysTest {
    @Test
    fun readsTheRecordOfCroc() {
        val message = message(
            // An alias comes before the records that it leads to.
            record(5, byteArrayOf(1, 'a'.code.toByte(), 0)),
            record(16, string("v=spf1 -all")),
            record(16, string("v=croc1;relays=one.example:9009,") + string("[2001:db8::1]:1234")),
        )
        assertEquals(
            listOf(Relay("one.example", 9009), Relay("2001:db8::1", 1234)),
            parseRelays(txtRecords(message)),
        )
    }

    @Test
    fun refusesListsThatCrocWouldRefuse() {
        val prefix = "v=croc1;relays="
        fun count(relays: List<String>) = parseRelays(listOf(prefix + relays.joinToString(","))).size
        val many = List(65) { "relay$it.example:9009" }
        assertEquals(64, count(many.take(64)))
        assertEquals(0, count(many))
        assertEquals(2, count(listOf("one.example:9009", " two.example:9009 ")))
        val invalid = listOf(
            "", "one.example", "one.example:0", "one.example:09009", "http://one.example:9009",
            "2001:db8::1", "ONE.example:9009", "a?b:9009", "a#b:9009", "a@b:9009", "a\\b:9009",
        )
        for (relay in invalid) assertEquals(relay, 0, count(listOf("one.example:9009", relay)))
        fun long(length: Int) = "a".repeat(length - prefix.length - ":9009".length) + ":9009"
        assertEquals(1, count(listOf(long(16384))))
        assertEquals(0, count(listOf(long(16385))))
        val list = prefix + "one.example:9009"
        assertEquals(1, parseRelays(listOf("v=croc2;relays=x", list)).size)
        assertEquals(0, parseRelays(listOf(list, list)).size)
        assertEquals(0, parseRelays(emptyList()).size)
    }

    @Test
    fun findsNothingInADamagedMessage() {
        val message = message(record(16, string("v=croc1;relays=one.example:9009")))
        assertEquals(1, txtRecords(message).size)
        for (length in message.indices) {
            assertEquals(emptyList<String>(), txtRecords(message.copyOf(length)))
        }
        assertEquals(emptyList<String>(), txtRecords(ByteArray(600) { -1 }))
        // This string claims to be longer than its record, and takes from the next.
        val text = string("v=croc1;relays=one.example:9009")
        text[0] = (text[0] + 5).toByte()
        assertEquals(emptyList<String>(), txtRecords(message(record(16, text), record(16, text))))
    }

    /** Returns an answer to a question about relays.getcroc.com. */
    private fun message(vararg records: ByteArray): ByteArray =
        byteArrayOf(0, 0, -127, -128, 0, 1, 0, records.size.toByte(), 0, 0, 0, 0) +
            string("relays") + string("getcroc") + string("com") + byteArrayOf(0, 0, 16, 0, 1) +
            records.fold(ByteArray(0), ByteArray::plus)

    /** Returns a record whose name points to the one in the question. */
    private fun record(type: Byte, data: ByteArray): ByteArray =
        byteArrayOf(-64, 12, 0, type, 0, 1, 0, 0, 0, 60, 0, data.size.toByte()) + data

    private fun string(text: String) = byteArrayOf(text.length.toByte()) + text.toByteArray()
}
