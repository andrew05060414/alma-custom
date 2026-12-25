package me.yetone.alma.artifacts

import kotlinx.coroutines.runBlocking
import me.yetone.alma.settings.DictationEngine
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.nio.ByteBuffer
import java.nio.ByteOrder

/** The recording handed to the paired computer, and what its answer means. */
class ComputerDictationTest {
    private fun ComputerReader.hear(vararg v: Int, times: Int = 4000) = repeat(times) {
        val b = ShortArray(v.size) { i -> v[i].toShort() }
        take(b, b.size)
    }

    @Test fun theWholeRecordingGoesAsOneWav() = runBlocking {
        var sent: ByteArray? = null
        val r = ComputerReader({ sent = it; " 明天九点 stand-up。\n" })
        r.hear(1, -2, 300)
        assertEquals("明天九点 stand-up。", r.finish())
        assertNull(r.failure)
        val wav = ByteBuffer.wrap(sent!!).order(ByteOrder.LITTLE_ENDIAN)
        assertEquals("RIFF", String(sent!!, 0, 4))
        assertEquals("WAVEfmt ", String(sent!!, 8, 8))
        assertEquals(16000, wav.getInt(24))
        assertEquals(24000, wav.getInt(40))
        assertEquals(sent!!.size, 44 + 24000)
        assertArrayEquals(shortArrayOf(1, -2, 300), ShortArray(3) { wav.getShort(44 + it * 2) })
    }

    @Test fun onlyTheSamplesReadAreKept() = runBlocking {
        var size = 0
        val r = ComputerReader({ size = it.size; "好" })
        r.take(ShortArray(8000), 5000)
        r.finish()
        assertEquals(44 + 10000, size)
    }

    @Test fun aSlipIsNotSentAndIsNoFailure() = runBlocking {
        var calls = 0
        val r = ComputerReader({ calls += 1; "x" })
        r.take(ShortArray(1024), 1024)
        assertNull(r.finish())
        assertNull(r.failure)
        assertEquals(0, calls)
    }

    @Test fun silenceIsNoFailureButARefusalIs() = runBlocking {
        val quiet = ComputerReader({ "。" }).also { it.hear(0, 0) }
        assertNull(quiet.finish())
        assertNull(quiet.failure)
        val refused = ComputerReader({ throw IllegalStateException("No speech provider is set up") }, log = {}).also { it.hear(0, 0) }
        assertNull(refused.finish())
        assertNotNull(refused.failure)
    }

    @Test fun theEngineNeedsNoModelAndWaitsLongerThanThePhones() {
        assertTrue(DictationEngine.Computer.models.isEmpty())
        assertEquals("computer", DictationEngine.Computer.raw)
        assertTrue(ComputerPipe(ComputerReader({ "" })).settleMs > ComputerReader.LIMIT_MS)
    }
}
