// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

/**
 * Returns a lowercase age key or null if the code isn't a public key.
 * A QR code can hold more letters in uppercase. Bech32 permits either
 * case, but doesn't allow the two in one key.
 */
fun canonicalRecipientKey(text: String): String? {
    if (text.any { it.code > 127 }) return null
    val lower = text.lowercase()
    if (text != lower && text != text.uppercase()) return null
    return lower.takeIf(::isPublicKey)
}

/** What comes before the last 1 of a post-quantum public key. */
private const val PREFIX = "age1pq"
private const val KEY_LENGTH = 1959
private const val BECH32 = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"
private val GENERATOR = intArrayOf(0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3)

/**
 * The app checks the Bech32 checksum of the post-quantum age key in the
 * invitation. The helper checks the rest.
 */
fun isPublicKey(text: String): Boolean {
    if (text.length != KEY_LENGTH || !text.startsWith("${PREFIX}1")) return false
    val data = text.drop(PREFIX.length + 1).map(BECH32::indexOf)
    if (-1 in data) return false
    var sum = 1
    for (value in PREFIX.map { it.code shr 5 } + 0 + PREFIX.map { it.code and 31 } + data) {
        val top = sum ushr 25
        sum = (sum and 0x1ffffff shl 5) xor value
        for ((i, term) in GENERATOR.withIndex()) if (top shr i and 1 == 1) sum = sum xor term
    }
    return sum == 1
}
