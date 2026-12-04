package com.sousoulebarbu.yuzu

import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

class SyncProtocolTest {
    @Test
    fun updatesTemporaryReferencesAndKeepsPreviouslySentPayloadsIntact() {
        val create = operation("create", "list", -1, """{"name":"Courses"}""", "create")
        val unsent = operation("next", "section", -2, """{"list_id":-1,"name":"Fruits"}""", "create")
        val sent = operation("old", "list", -1, """{"name":"Courses du jour"}""")
        val record = queue(listOf(create, unsent, sent), listOf("create", "old"))

        SyncWorker.acknowledge(record, listOf(create), receipt("create", "list", -1, 21, 100))

        val operations = record.getJSONArray("operations")
        assertEquals(2, operations.length())
        assertEquals(21L, operations.getJSONObject(0).getJSONObject("values").getLong("list_id"))
        assertEquals(-1L, operations.getJSONObject(1).getLong("entity_id"))
        assertEquals("old", record.getJSONArray("sent_ids").getString(0))
        assertEquals(21L, record.getJSONObject("aliases").getJSONObject("list").getLong("-1"))
        assertTrue(record.getBoolean("native_rebase"))
        assertEquals(100L, record.getJSONObject("snapshot").getLong("generated_at"))
    }

    @Test
    fun invalidReceiptLeavesThePendingOperationInPlace() {
        val operation = operation("first", "item", 7, """{"completed":true}""")
        val record = queue(listOf(operation), listOf("first"))

        assertThrows(IllegalStateException::class.java) {
            SyncWorker.acknowledge(record, listOf(operation), receipt("first", "item", 8, 8, 100))
        }

        assertEquals("first", record.getJSONArray("operations").getJSONObject(0).getString("id"))
        assertFalse(record.has("native_rebase"))
    }

    @Test
    fun receiptDoesNotOverwriteANewerSnapshotAlreadyReadByTheInterface() {
        val operation = operation("first", "item", 7, """{"completed":true}""")
        val record = queue(listOf(operation), listOf("first"))
        record.put("snapshot", snapshot(200))

        SyncWorker.acknowledge(record, listOf(operation), receipt("first", "item", 7, 7, 100))

        assertEquals(0, record.getJSONArray("operations").length())
        assertEquals(200L, record.getJSONObject("snapshot").getLong("generated_at"))
    }

    private fun queue(operations: List<JSONObject>, sent: List<String>) = JSONObject()
        .put("operations", JSONArray(operations))
        .put("sent_ids", JSONArray(sent))
        .put("snapshot", snapshot(0))
        .put("aliases", JSONObject("""{"list":{},"section":{},"item":{}}"""))

    private fun operation(id: String, entity: String, entityID: Long, values: String, action: String = "update") =
        JSONObject().put("id", id).put("entity", entity).put("entity_id", entityID)
            .put("action", action).put("values", JSONObject(values))

    private fun receipt(id: String, entity: String, entityID: Long, serverID: Long, time: Long) =
        JSONObject().put("snapshot", snapshot(time)).put("results", JSONArray().put(
            JSONObject().put("id", id).put("entity", entity)
                .put("entity_id", entityID).put("server_id", serverID)
        ))

    private fun snapshot(time: Long) = JSONObject("""{"lists":[],"sections":[],"items":[]}""")
        .put("generated_at", time)
}
