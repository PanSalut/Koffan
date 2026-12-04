package com.sousoulebarbu.yuzu

import android.content.Context
import android.webkit.CookieManager
import androidx.work.BackoffPolicy
import androidx.work.Constraints
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.Worker
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import org.json.JSONArray
import org.json.JSONException
import org.json.JSONObject
import java.io.IOException
import java.net.HttpURLConnection
import java.net.URL
import java.util.concurrent.TimeUnit

class SyncWorker(context: Context, parameters: WorkerParameters) : Worker(context, parameters) {
    override fun doWork(): Result {
        val origin = inputData.getString(ORIGIN) ?: return Result.failure()
        val recovery = inputData.getBoolean(RECOVERY, false)
        val deadline = System.nanoTime() + TimeUnit.MINUTES.toNanos(7)
        var firstBatch = true
        try {
            while (!isStopped && System.nanoTime() < deadline) {
                val batch = QueueStore.update(applicationContext, origin) { record, save ->
                    if (record == null || (firstBatch && recovery && record.has("native_error"))) {
                        return@update Batch.Empty
                    }
                    prepare(record, save)
                }
                when (batch) {
                    Batch.Empty -> return Result.success()
                    Batch.WaitingForUndo -> return Result.retry()
                    is Batch.Ready -> {
                        val response = upload(origin, batch)
                        if (isStopped) return Result.retry()
                        val continueSync = QueueStore.update(applicationContext, origin) { record, save ->
                            if (record?.optString("client_id") != batch.clientId) return@update false
                            checkNotNull(record)
                            if (response.status in PERMANENT_ERRORS) {
                                val pending = record.getJSONArray("operations").objects()
                                if (pending.isEmpty()) return@update false
                                val operationID = response.body?.optString("operation_id")?.takeIf { it.isNotEmpty() }
                                if (operationID != null && pending.none { it.getString("id") == operationID }) return@update true
                                record.put("native_error", JSONObject().put("status", response.status)
                                    .put("operationId", operationID ?: JSONObject.NULL))
                                save()
                                return@update false
                            }
                            if (response.status !in 200..299) throw IOException("Sync HTTP ${response.status}")
                            acknowledge(record, batch.operations, checkNotNull(response.body))
                            save()
                            true
                        }
                        QueueStore.onWorkerChange?.invoke(origin)
                        if (!continueSync) return Result.success()
                    }
                }
                firstBatch = false
            }
        } catch (_: IOException) {
            return Result.retry()
        } catch (_: JSONException) {
            return Result.retry()
        } catch (_: IllegalStateException) {
            return Result.retry()
        }
        return Result.retry()
    }

    private fun prepare(record: JSONObject, save: () -> Unit): Batch {
        val owner = record.getString("owner")
        val pending = record.getJSONArray("operations").objects()
        if (pending.isEmpty()) return Batch.Empty
        val now = System.currentTimeMillis()
        val undo = record.optJSONObject("undo_deadlines")
        val operations = pending.filter { (undo?.optLong(it.getString("id")) ?: 0) <= now }.take(100)
        if (operations.isEmpty()) return Batch.WaitingForUndo
        val sent = record.getJSONArray("sent_ids").strings().toMutableSet()
        for (operation in operations) {
            val id = operation.getString("id")
            sent.add(id)
            undo?.remove(id)
        }
        record.put("sent_ids", JSONArray(sent.toList()))
        save()
        return Batch.Ready(owner, record.getString("client_id"), operations)
    }

    private fun upload(origin: String, batch: Batch.Ready): Reply {
        val endpoint = "$origin/api/offline/sync"
        val payload = JSONObject().put("client_id", batch.clientId).put("operations", JSONArray(batch.operations))
            .toString().toByteArray(Charsets.UTF_8)
        val connection = URL(endpoint).openConnection() as HttpURLConnection
        try {
            connection.instanceFollowRedirects = false
            connection.connectTimeout = 12_000
            connection.readTimeout = 20_000
            connection.requestMethod = "POST"
            connection.doOutput = true
            connection.setFixedLengthStreamingMode(payload.size)
            connection.setRequestProperty("Content-Type", "application/json")
            connection.setRequestProperty("X-Koffan-Offline-Owner", batch.owner)
            CookieManager.getInstance().getCookie(endpoint)?.let { connection.setRequestProperty("Cookie", it) }
            connection.outputStream.use { it.write(payload) }

            val status = connection.responseCode
            if (status in 300..399) return Reply(401, null)
            val body = when (status) {
                in 200..299 -> JSONObject(connection.inputStream.bufferedReader(Charsets.UTF_8).use { it.readText() })
                in PERMANENT_ERRORS -> connection.errorStream?.bufferedReader(Charsets.UTF_8)?.use {
                    try { JSONObject(it.readText()) } catch (_: JSONException) { null }
                }
                else -> null
            }
            return Reply(status, body)
        } finally {
            connection.disconnect()
        }
    }

    private data class Reply(val status: Int, val body: JSONObject?)

    private sealed interface Batch {
        data object Empty : Batch
        data object WaitingForUndo : Batch
        data class Ready(val owner: String, val clientId: String, val operations: List<JSONObject>) : Batch
    }

    companion object {
        private const val ORIGIN = "origin"
        private const val RECOVERY = "recovery"
        private val PERMANENT_ERRORS = setOf(400, 401, 403, 404, 409, 413, 422)
        private val connected = Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build()

        internal fun schedule(context: Context, origin: String) {
            val request = OneTimeWorkRequestBuilder<SyncWorker>()
                .setInputData(workDataOf(ORIGIN to origin))
                .setConstraints(connected)
                .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, 10, TimeUnit.SECONDS)
                .build()
            WorkManager.getInstance(context).enqueueUniqueWork("upload:$origin", ExistingWorkPolicy.APPEND_OR_REPLACE, request)
        }

        // Recovers the narrow window between an atomic file commit and WorkManager
        // persisting the corresponding one-time request.
        internal fun registerRecovery(context: Context, origin: String) {
            val request = PeriodicWorkRequestBuilder<QueueRecovery>(15, TimeUnit.MINUTES)
                .setInputData(workDataOf(ORIGIN to origin))
                .setConstraints(connected)
                .build()
            WorkManager.getInstance(context)
                .enqueueUniquePeriodicWork("recover:$origin", ExistingPeriodicWorkPolicy.KEEP, request)
        }

        internal fun recover(context: Context, origin: String) {
            val request = OneTimeWorkRequestBuilder<SyncWorker>()
                .setInputData(workDataOf(ORIGIN to origin, RECOVERY to true))
                .setConstraints(connected)
                .build()
            WorkManager.getInstance(context).enqueueUniqueWork("upload:$origin", ExistingWorkPolicy.KEEP, request)
        }

        internal fun acknowledge(record: JSONObject, operations: List<JSONObject>, reply: JSONObject) {
            val sent = operations.associateBy { it.getString("id") }
            val results = reply.getJSONArray("results").objects()
            check(results.isNotEmpty())
            val acked = mutableSetOf<String>()
            for (result in results) {
                val id = result.getString("id")
                val operation = checkNotNull(sent[id])
                check(acked.add(id) && result.getString("entity") == operation.getString("entity") &&
                    result.getLong("entity_id") == operation.getLong("entity_id") && result.getLong("server_id") > 0)
            }
            val snapshot = reply.getJSONObject("snapshot")
            for (collection in listOf("lists", "sections", "items")) snapshot.getJSONArray(collection)
            val aliases = record.getJSONObject("aliases")
            for (result in results) {
                val temporary = result.getLong("entity_id")
                if (temporary < 0) aliases.getJSONObject(result.getString("entity"))
                    .put(temporary.toString(), result.getLong("server_id"))
            }
            val previouslySent = record.getJSONArray("sent_ids").strings().filterNot(acked::contains).toSet()
            val remaining = record.getJSONArray("operations").objects().filterNot { it.getString("id") in acked }
            for (operation in remaining) {
                if (operation.getString("id") in previouslySent) continue
                remap(operation, "entity_id", aliases.getJSONObject(operation.getString("entity")))
                val values = operation.getJSONObject("values")
                remap(values, "list_id", aliases.getJSONObject("list"))
                remap(values, "section_id", aliases.getJSONObject("section"))
            }
            record.put("operations", JSONArray(remaining))
            record.put("sent_ids", JSONArray(previouslySent.toList()))
            if (snapshot.optLong("generated_at") >= record.getJSONObject("snapshot").optLong("generated_at")) {
                record.put("snapshot", snapshot)
            }
            record.put("initialized", true)
            record.put("native_rebase", true)
            record.remove("native_error")
        }

        private fun remap(container: JSONObject, field: String, aliases: JSONObject) {
            val id = container.optionalLong(field) ?: return
            val mapped = aliases.optionalLong(id.toString()) ?: return
            container.put(field, mapped)
        }
    }
}

class QueueRecovery(context: Context, parameters: WorkerParameters) : Worker(context, parameters) {
    override fun doWork(): Result {
        val origin = inputData.getString("origin") ?: return Result.failure()
        val record = QueueStore.read(applicationContext, origin)
        if (record != null && record.getJSONArray("operations").length() > 0 && !record.has("native_error")) {
            SyncWorker.recover(applicationContext, origin)
        }
        return Result.success()
    }
}

private fun JSONArray.objects(): List<JSONObject> = List(length(), ::getJSONObject)
private fun JSONArray.strings(): List<String> = List(length(), ::getString)
