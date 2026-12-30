// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import com.google.zxing.BinaryBitmap
import com.google.zxing.DecodeHintType
import com.google.zxing.LuminanceSource
import com.google.zxing.PlanarYUVLuminanceSource
import com.google.zxing.ReaderException
import com.google.zxing.Result
import com.google.zxing.common.GlobalHistogramBinarizer
import com.google.zxing.common.HybridBinarizer
import com.google.zxing.multi.qrcode.QRCodeMultiReader
import com.google.zxing.qrcode.QRCodeReader
import java.io.ByteArrayOutputStream

/**
 * Returns the text of a QR code in a greyscale image, or null if there is
 * none. The image has one byte per pixel and [stride] bytes per row. The code
 * may be rotated, and it may be light on a dark background.
 */
fun decodeQr(luma: ByteArray, stride: Int, width: Int, height: Int): String? =
    decodePayload(luma, stride, width, height)?.toString(Charsets.UTF_8)

/**
 * A code is read once with each of these. Both turn every byte into a single
 * character, but none of those above 127 into the same one. A character is
 * therefore only different if it comes from a byte without an explicit encoding.
 */
private val charsets = listOf("ISO-8859-1", "KOI8-R")

fun decodePayload(luma: ByteArray, stride: Int, width: Int, height: Int): ByteArray? {
    val source = PlanarYUVLuminanceSource(luma, stride, height, 0, 0, width, height, false)
    return decode(source) ?: decode(source.invert())
}

// The first binarizer copes with shadows, and the second one is much better at
// dense codes.
private fun decode(source: LuminanceSource): ByteArray? =
    listOf(HybridBinarizer(source), GlobalHistogramBinarizer(source)).firstNotNullOfOrNull {
        val image = BinaryBitmap(it)
        // The plain reader fails if a part of the code looks like one of its
        // corners. The other one tries all combinations of corners.
        payloadOrNull { hints -> QRCodeReader().decode(image, hints) }
            ?: payloadOrNull { hints -> QRCodeMultiReader().decodeMultiple(image, hints).firstOrNull() }
    }

private fun payloadOrNull(read: (Map<DecodeHintType, *>) -> Result?): ByteArray? = try {
    val (latin, other) = charsets.map { read(mapOf(DecodeHintType.CHARACTER_SET to it))?.text }
    if (latin.isNullOrEmpty() || other == null) null else restore(latin, other)
} catch (_: ReaderException) {
    null
}

/**
 * Keeps the original bytes where the two texts differ. The rest of a QR code,
 * such as numbers, kanji and text with an explicit encoding, becomes UTF-8.
 */
private fun restore(latin: String, other: String): ByteArray {
    val result = ByteArrayOutputStream()
    var encoded = false
    var i = 0
    while (i < latin.length) {
        val c = latin.codePointAt(i)
        if (c != other.codePointAt(i)) {
            result.write(c)
        } else {
            if (c > 127) encoded = true
            result.write(String(Character.toChars(c)).toByteArray())
        }
        i += Character.charCount(c)
    }
    val bytes = result.toByteArray()
    val valid = bytes.toString(Charsets.UTF_8).toByteArray().contentEquals(bytes)
    // The bytes next to such text are text too. If they aren't UTF-8, they are
    // in the encoding that a QR code has by default.
    return if (encoded && !valid) latin.toByteArray() else bytes
}
