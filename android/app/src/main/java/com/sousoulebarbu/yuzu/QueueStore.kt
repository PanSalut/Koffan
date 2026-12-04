package com.sousoulebarbu.yuzu

import android.content.Context
import android.util.AtomicFile
import org.json.JSONObject
import java.io.File
import java.io.FileNotFoundException
import java.security.MessageDigest
import java.util.concurrent.Executors

internal object QueueStore {
    val io = Executors.newSingleThreadExecutor()

    @Volatile
    var onWorkerChange: ((String) -> Unit)? = null

    // The WebView and worker share a process. AtomicFile makes a committed record
    // survive a process exit, while the monitor serializes read/modify/write.
    @Synchronized
    fun open(context: Context, origin: String, owner: String): JSONObject? {
        val record = read(context, origin)
        if (record != null && record.optString("owner") != owner) {
            file(context, origin).delete()
            return null
        }
        return record
    }

    @Synchronized
    fun read(context: Context, origin: String): JSONObject? {
        val file = file(context, origin)
        return try {
            JSONObject(String(file.readFully(), Charsets.UTF_8))
        } catch (_: FileNotFoundException) {
            null
        }
    }

    @Synchronized
    fun compareAndSet(
        context: Context,
        origin: String,
        request: JSONObject,
    ): Boolean {
        val owner = request.getString("owner")
        val current = read(context, origin)
        val record = request.getJSONObject("record")
        if (record.getString("owner") != owner ||
            current?.optString("owner")?.let { it != owner } == true ||
            current?.getLong("revision") != request.optionalLong("revision") ||
            current?.getString("client_id") != request.optString("clientId").ifEmpty { null }
        ) return false

        require(record.getLong("revision") == (current?.getLong("revision") ?: 0L) + 1)
        require(current == null || current.getString("client_id") == record.getString("client_id"))
        val previous = current?.optJSONArray("operations")
        val operations = record.getJSONArray("operations")
        val changed = previous?.toString() != operations.toString()
        val needsUpload = changed && operations.length() > 0 &&
            ((previous?.length() ?: 0) == 0 || current?.has("native_error") == true)
        if (changed) record.remove("native_error")
        write(context, origin, record)
        if (needsUpload) {
            SyncWorker.schedule(context, origin)
        }
        return true
    }

    @Synchronized
    fun <T> update(context: Context, origin: String, change: (JSONObject?, () -> Unit) -> T): T {
        val record = read(context, origin)
        return change(record) {
            checkNotNull(record)
            record.put("revision", record.getLong("revision") + 1)
            write(context, origin, record)
        }
    }

    private fun write(context: Context, origin: String, record: JSONObject) {
        val file = file(context, origin)
        val output = file.startWrite()
        try {
            output.write(record.toString().toByteArray(Charsets.UTF_8))
            file.finishWrite(output)
        } catch (error: Exception) {
            file.failWrite(output)
            throw error
        }
    }

    private fun file(context: Context, origin: String): AtomicFile {
        val hash = MessageDigest.getInstance("SHA-256").digest(origin.toByteArray(Charsets.UTF_8))
        val filename = hash.joinToString("") { "%02x".format(it) }
        return AtomicFile(File(context.noBackupFilesDir, "queue-$filename.json"))
    }
}

internal fun JSONObject.optionalLong(key: String): Long? = if (isNull(key)) null else getLong(key)
