// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import java.security.MessageDigest

/** One session starts with two croc rooms and a challenge. */
class Invitation private constructor(
    val text: String,
    val relay: Relay,
    val privateRelay: Boolean,
    val download: Boolean,
) {
    companion object {
        /** The version of the whole protocol, as in `internal/protocol`. */
        const val VERSION = 1

        // All versions start like this. The rest can change.
        private val start = Regex("^QROC-(?:SESSION|FILES)(0|[1-9][0-9]{0,3}) ")
        private val secret = Regex("[A-Z2-7]{26,64}")
        private val hex = Regex("(?:[0-9A-F]{2}){1,256}")

        private fun decode(text: String): String? {
            if (!hex.matches(text)) return null
            val bytes = ByteArray(text.length / 2) { i ->
                text.substring(i * 2, i * 2 + 2).toInt(16).toByte()
            }
            return String(bytes, Charsets.UTF_8).takeIf { it.toByteArray().contentEquals(bytes) }
        }

        /** The version that a pairing QR is for, or null for any other code. */
        fun version(text: String): Int? = start.find(text)?.groupValues?.get(1)?.toInt()

        fun parse(text: String): Invitation? {
            if (version(text) != VERSION) return null
            val fields = text.split(' ', limit = 8)
            if (fields.size != 8) return null
            val download = text.startsWith("QROC-FILES")
            val privateRelay = when (fields[1]) {
                "PUBLIC" -> false
                "PRIVATE" -> true
                else -> return null
            }
            val relay = Relay.fromQR(fields[2]) ?: return null
            if (!(3..5).all { secret.matches(fields[it]) }) return null
            if (fields[3].take(4) == fields[4].take(4)) return null
            val password = if (fields[6] == "-") "" else decode(fields[6]) ?: return null
            if (!privateRelay && password.isNotEmpty()) return null
            if (canonicalRecipientKey(fields[7]) == null) return null
            return Invitation(text, relay, privateRelay, download)
        }
    }
}

/** The camera may see frames more than once, in any order and at different sizes. */
class InvitationReader {
    private var checksum = ""
    private var data = CharArray(0)
    private var received = 0

    val progress: Int?
        get() = if (data.isEmpty()) null else received * 100 / data.size

    /** The version of the pairing QR that was just read, if it isn't ours. */
    var otherVersion: Int? = null
        private set

    fun clear() {
        data.fill('\u0000')
        data = CharArray(0)
        checksum = ""
        received = 0
    }

    /** Only a complete, validated invitation can start a transfer. */
    fun read(text: String): Invitation? {
        otherVersion = null
        if (!text.startsWith("QF1 ")) return parse(text)?.also { clear() }
        val fields = FRAME.matchEntire(text)?.destructured ?: return null
        val (tag, start, length, part) = fields
        val offset = start.toInt()
        val size = length.toInt()
        if (size !in 1..4096 || offset + part.length > size) return null

        if (tag != checksum || data.size != size) {
            clear()
            checksum = tag
            data = CharArray(size)
        }
        for ((i, c) in part.withIndex()) {
            val pos = offset + i
            when (data[pos]) {
                '\u0000' -> {
                    data[pos] = c
                    received++
                }
                c -> Unit
                else -> {
                    clear()
                    return null
                }
            }
        }
        if (received < size) return null
        val invitation = data.concatToString()
        clear()
        val digest = MessageDigest.getInstance("SHA-256").digest(invitation.toByteArray())
        val actual = digest.take(16).joinToString("") { "%02X".format(it.toInt() and 0xff) }
        return if (actual == tag) parse(invitation) else null
    }

    private fun parse(text: String): Invitation? {
        otherVersion = Invitation.version(text)?.takeIf { it != Invitation.VERSION }
        return Invitation.parse(text)
    }

    companion object {
        private val FRAME = Regex("""QF1 ([0-9A-F]{32}) ([0-9]{4})/([0-9]{4}) ([ -~]+)""")
    }
}
