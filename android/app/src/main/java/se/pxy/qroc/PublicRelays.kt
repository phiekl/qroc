// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import android.annotation.SuppressLint
import android.content.Context
import android.net.DnsResolver
import android.os.CancellationSignal
import java.io.IOException
import java.nio.BufferUnderflowException
import java.nio.ByteBuffer
import java.util.concurrent.CompletableFuture
import java.util.concurrent.ExecutionException
import java.util.concurrent.TimeUnit
import java.util.concurrent.TimeoutException

/** The phone checks public invitations against croc's current relay list. */
object PublicRelays {
    private const val NAME = "relays.getcroc.com"
    private const val TIMEOUT_SECONDS = 15L

    /** Only relays in the current DNS answer can be selected. */
    fun load(context: Context): List<Relay> {
        val relays = try {
            parseRelays(txtRecords(lookUp()))
        } catch (e: ExecutionException) {
            throw IOException(context.getString(R.string.relays_not_found, NAME), e)
        } catch (e: TimeoutException) {
            throw IOException(context.getString(R.string.relays_not_found, NAME), e)
        }
        if (relays.isEmpty()) throw IOException(context.getString(R.string.relays_not_found, NAME))
        return relays
    }

    /** Returns the answer of the phone's name server as it is. */
    // Lint only knows some of the types, and Android 16 has no other way to get a
    // resolver.
    @SuppressLint("WrongConstant")
    @Suppress("DEPRECATION")
    private fun lookUp(): ByteArray {
        val result = CompletableFuture<ByteArray>()
        val cancel = CancellationSignal()
        val callback = object : DnsResolver.Callback<ByteArray> {
            override fun onAnswer(answer: ByteArray, rcode: Int) {
                result.complete(answer)
            }

            override fun onError(error: DnsResolver.DnsException) {
                result.completeExceptionally(error)
            }
        }
        DnsResolver.getInstance().rawQuery(
            null, NAME, DnsResolver.CLASS_IN, TYPE_TXT, DnsResolver.FLAG_EMPTY,
            Runnable::run, cancel, callback,
        )
        try {
            return result.get(TIMEOUT_SECONDS, TimeUnit.SECONDS)
        } finally {
            cancel.cancel()
        }
    }
}

private const val TYPE_TXT = 16

private const val MAX_RELAYS = 64
private const val MAX_LIST_BYTES = 16384

/**
 * Returns the relays in TXT records as croc writes them. Like croc, it returns
 * none if there is more than one list, or if anything in the list is wrong.
 */
fun parseRelays(records: List<String>): List<Relay> {
    val prefix = "v=croc1;relays="
    val list = records.map(String::trim).singleOrNull { it.startsWith(prefix) } ?: return emptyList()
    if (list.toByteArray().size > MAX_LIST_BYTES) return emptyList()
    val entries = list.removePrefix(prefix).split(",").map(String::trim)
    // The TXT record must include an explicit port for each relay.
    val relays = entries.mapNotNull { entry -> Relay.parse(entry)?.takeIf { "$it" == entry } }
    val distinct = entries.distinctBy(String::lowercase)
    val valid = relays.size == entries.size && distinct.size == entries.size
    return if (valid && entries.size <= MAX_RELAYS) relays else emptyList()
}

/** Returns the TXT records in a DNS message, or none if it is damaged. */
fun txtRecords(message: ByteArray): List<String> {
    val data = ByteBuffer.wrap(message)
    fun byte() = data.get().toInt() and 0xff
    fun short() = data.getShort().toInt() and 0xffff
    fun skip(count: Int) = data.position(data.position() + count)
    fun skipName() {
        while (true) {
            val length = byte()
            if (length >= 0xc0) skip(1) // It goes on elsewhere in the message.
            if (length == 0 || length >= 0xc0) return
            skip(length)
        }
    }

    val records = mutableListOf<String>()
    try {
        skip(4)
        val questions = short()
        val answers = short()
        skip(4)
        repeat(questions) {
            skipName()
            skip(4)
        }
        repeat(answers) {
            skipName()
            val type = short()
            skip(6)
            val end = short() + data.position()
            if (type == TYPE_TXT) {
                // A record consists of strings of at most 255 bytes.
                val text = StringBuilder()
                while (data.position() < end) {
                    text.append(String(ByteArray(byte()).also(data::get)))
                }
                records += text.toString()
            } else {
                data.position(end)
            }
            // The last string may not go on after the record.
            if (data.position() != end) return emptyList()
        }
    } catch (_: BufferUnderflowException) {
        return emptyList()
    } catch (_: IllegalArgumentException) {
        return emptyList()
    }
    return records
}
