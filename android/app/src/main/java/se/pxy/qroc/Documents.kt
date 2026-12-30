// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import android.content.ContentResolver
import android.content.Context
import android.net.Uri
import android.provider.DocumentsContract
import android.provider.OpenableColumns
import android.text.format.Formatter
import org.json.JSONArray
import org.json.JSONObject
import java.io.IOException
import java.io.OutputStream
import java.util.UUID

/**
 * A local URI never goes to the helper or the other device. [found] is false if
 * a saved file may have another name.
 */
data class Document(
    val name: String, val size: Long, val uri: Uri? = null, val found: Boolean = true,
) {
    /** Check the same filename rules as File.Validate before offering a transfer. */
    fun valid(): Boolean {
        if (size < -1 || name == "." || name == ".." || name.toByteArray().size > 255) return false
        var visible = false
        var i = 0
        while (i < name.length) {
            val c = name.codePointAt(i)
            i += Character.charCount(c)
            if (c == 0x200c || c == 0x200d) continue
            if (c == '/'.code || c == '\\'.code) return false
            when (Character.getType(c).toByte()) {
                Character.CONTROL, Character.FORMAT, Character.SURROGATE,
                Character.LINE_SEPARATOR, Character.PARAGRAPH_SEPARATOR -> return false
                Character.SPACE_SEPARATOR -> Unit
                else -> visible = true
            }
        }
        return visible
    }

    fun metadata(): JSONObject = JSONObject().put("name", name).put("size", size)

    companion object {
        fun selected(resolver: ContentResolver, uri: Uri): Document {
            val fields = arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE)
            resolver.query(uri, fields, null, null, null)?.use {
                if (it.moveToFirst()) {
                    val name = it.getString(0) ?: throw IOException("Missing filename")
                    return Document(name, if (it.isNull(1)) -1 else it.getLong(1), uri)
                }
            }
            throw IOException("Missing document")
        }

        fun offered(files: JSONArray): List<Document> = List(files.length()) {
            val file = files.getJSONObject(it)
            Document(file.getString("name"), file.getLong("size"))
        }.distinctNames()
    }
}

/** Android saves these as underscores. An offer has no other such characters. */
private val REPLACED = Regex("""["*:<>?|]""")

/**
 * Give repeated names separate destinations before presenting the offer. If two
 * names only became the same on the disk, Android would have to add a number
 * itself, and it fails when a long name has no room for that.
 */
internal fun List<Document>.distinctNames(): List<Document> {
    val used = mutableSetOf<String>()
    return map { file ->
        val original = file.name.replace(REPLACED, "_")
        var name = original
        var index = 2
        while (!used.add(name.lowercase())) name = numbered(original, index++)
        file.copy(name = name)
    }
}

/**
 * Replace the offered names with those that the files got, as a provider may
 * change them. It may also not know a renamed file yet. The file is safe then,
 * and it keeps the name of the offer.
 */
internal fun List<Document>.savedNames(find: (Document) -> String): List<Document> = map {
    try {
        it.copy(name = find(it))
    } catch (_: Exception) {
        it.copy(found = false)
    }
}

/** Shorten a long name before its extension to make room for the number. */
private fun numbered(name: String, index: Int): String {
    val dot = name.lastIndexOf('.')
    var stem = if (dot < 0) name else name.substring(0, dot)
    val extension = name.substring(stem.length)
    while ("$index-$stem$extension".toByteArray().size > 255) {
        if (stem.isNotEmpty()) stem = stem.substring(0, stem.offsetByCodePoints(stem.length, -1))
        if (stem.isEmpty()) return "$index-file"
    }
    return "$index-$stem$extension"
}

fun Context.fileSize(size: Long): String =
    if (size < 0) getString(R.string.unknown_size) else Formatter.formatFileSize(this, size)

fun Context.fileEntries(files: List<Document>): String = files.joinToString("\n\n") {
    val text = if (it.found) R.string.file_entry else R.string.file_entry_unsure
    getString(text, escape(it.name), fileSize(it.size))
}

private fun Context.fileTotal(files: List<Document>): String {
    val total = if (files.any { it.size < 0 }) -1L else files.sumOf { it.size }
    return resources.getQuantityString(R.plurals.total, files.size, files.size, fileSize(total))
}

fun Context.describe(files: List<Document>): String = fileEntries(files) + "\n\n" + fileTotal(files)

fun Context.summary(item: Sent): String = when (item) {
    is Sent.Files -> fileTotal(item.documents)
    is Sent.Payload -> getString(
        if (item.typed) R.string.sent_text else R.string.sent_scan,
        fileSize(item.bytes.size.toLong()),
    )
}

/** A fresh subdirectory keeps existing documents outside the transfer. */
class Destination(private val resolver: ContentResolver, tree: Uri) {
    private val parent = DocumentsContract.buildDocumentUriUsingTree(
        tree, DocumentsContract.getTreeDocumentId(tree),
    )
    val folder = "QROC-" + UUID.randomUUID().toString().take(12)
    private val directory = DocumentsContract.createDocument(
        resolver, parent, DocumentsContract.Document.MIME_TYPE_DIR, folder,
    ) ?: throw IOException("Could not create the destination directory")

    fun save(name: String, write: (OutputStream) -> Unit): Uri {
        val temp = DocumentsContract.createDocument(
            resolver, directory, "application/octet-stream", UUID.randomUUID().toString() + ".partial",
        ) ?: throw IOException("Could not create a temporary document")
        var saved = false
        try {
            val output = resolver.openOutputStream(temp) ?: throw IOException("Could not open file")
            output.use(write)
            val file = DocumentsContract.renameDocument(resolver, temp, name)
                ?: throw IOException("Could not finish saving the file")
            saved = true
            return file
        } finally {
            if (!saved) DocumentsContract.deleteDocument(resolver, temp)
        }
    }
}
