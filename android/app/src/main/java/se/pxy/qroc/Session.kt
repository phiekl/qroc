// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import android.util.Base64
import java.io.BufferedReader
import java.io.IOException
import java.util.concurrent.TimeUnit
import kotlin.concurrent.thread

private const val HISTORY_LIMIT = 100

/** A receipt keeps a copy of the message or just the file names and sizes. */
sealed class Sent {
    class Payload(data: ByteArray, val typed: Boolean) : Sent() {
        val bytes = data.copyOf()
    }

    class Files(val documents: List<Document>) : Sent()

    fun clear() {
        if (this is Payload) bytes.fill(0)
    }
}

/** The helper keeps the keys and the protocol state for the whole session. */
class Session(
    invite: Invitation,
    private val clock: () -> Long = System::nanoTime,
    private val launch: () -> Process,
) : AutoCloseable {
    val relay = invite.relay
    val download = invite.download
    val privateRelay = invite.privateRelay

    // Only the main thread updates the status and the count shown in the menu.
    var confirmed = false
        private set
    var transfersSent = 0L
        private set
    private val receipts = ArrayDeque<Sent>()
    val history: List<Sent> get() = receipts

    fun confirm() {
        confirmed = true
    }

    // Only the transfer worker reads replies. These exit codes also tell
    // us when the computer leaves while the phone is idle.
    fun watch(onEnd: (lost: Boolean) -> Unit) {
        val process = synchronized(this) { helper } ?: return
        thread(name = "session monitor") {
            val status = try {
                process.waitFor()
            } catch (_: InterruptedException) {
                return@thread
            }
            if (!closed && (status == 3 || status == 4)) onEnd(status == 4)
        }
    }

    fun sent(item: Sent) {
        transfersSent++
        receipts.addFirst(item)
        if (receipts.size > HISTORY_LIMIT) receipts.removeLast().clear()
    }

    private var helper: Process? = null
    private lateinit var replies: BufferedReader
    @Volatile
    var closed = false
        private set

    // The main thread reads this while a worker transfers files.
    @Volatile
    private var lastProgress = clock()

    /**
     * The time since the helper last got a request or replied. That also
     * shows progress for empty files and before the first block receipt.
     */
    val idleMs get() = TimeUnit.NANOSECONDS.toMillis(clock() - lastProgress)

    /** The helper gets no requests while the phone reads a file again. */
    fun progress() {
        lastProgress = clock()
    }

    /** A transfer runs on a worker thread. Closing the session can interrupt it. */
    fun exchange(request: String): String? {
        val process = synchronized(this) {
            if (closed) return null
            helper ?: launch().also {
                helper = it
                replies = it.inputStream.bufferedReader()
            }
        }
        progress()
        process.outputStream.write("$request\n".toByteArray())
        process.outputStream.flush()
        return replies.readLine().also { progress() }
    }

    @Synchronized
    override fun close() {
        closed = true
        receipts.forEach { it.clear() }
        receipts.clear()
        val process = helper ?: return
        helper = null
        if (!confirmed) {
            process.destroyForcibly()
            return
        }
        // Closing stdin asks the helper to notify the computer. Never
        // block the UI while the helper waits for an acknowledgement.
        thread(name = "end session") {
            try {
                process.outputStream.close()
                if (!process.waitFor(3, TimeUnit.SECONDS)) process.destroyForcibly()
            } catch (_: IOException) {
                process.destroyForcibly()
            } catch (_: InterruptedException) {
                process.destroyForcibly()
            }
        }
    }
}

/** What a transfer asks of the helper. Sending the same message again retries it. */
sealed class Message {
    /** The text of the complete pairing QR. */
    class Pairing(val text: String) : Message()

    class Verification(val text: String) : Message()

    /** Something that the user has scanned or typed. */
    class Scan(val bytes: ByteArray, val typed: Boolean) : Message() {
        // The activity clears the bytes when the user ends the session. A
        // worker that is about to send must not see that.
        val encoded: String = Base64.encodeToString(bytes, Base64.NO_WRAP)
    }

    class Upload(val files: List<Document>) : Message()

    data object Download : Message()
}
