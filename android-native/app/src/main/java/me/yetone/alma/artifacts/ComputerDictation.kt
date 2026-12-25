// The "Your computer" dictation engine: the phone's recognizer shows the
// words while the reader talks, and once they let go the recording goes to
// the paired computer, whose own speech service (its Settings → Voice)
// writes the words that are sent. When the computer can't be reached in
// time, or answers with nothing, the phone's words are sent instead.
//
// Below Android 13, and on a phone with no recognizer service, there are no
// words while talking: the computer's arrive after letting go.

package me.yetone.alma.artifacts

import android.speech.SpeechRecognizer
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.withTimeoutOrNull
import me.yetone.alma.networking.AlmaApi
import me.yetone.alma.support.Log
import me.yetone.alma.support.Platform
import java.io.ByteArrayOutputStream
import java.nio.ByteBuffer
import java.nio.ByteOrder

/** The paired computer as a speech recognizer. */
object ComputerSpeech {
    /** The computer on screen; AppModel sets it with each connection. */
    @Volatile var api: AlmaApi? = null

    const val FAILED = "Your computer couldn't write that down. Check its Settings → Voice, then try again."
    const val FELL_BACK = "Your computer didn't answer: these are the phone's words."

    /** Words while talking too, from the phone's recognizer fed our audio. */
    fun pipe(): DictationPipe {
        val reader = ComputerReader()
        return if (android.os.Build.VERSION.SDK_INT >= 33 && SpeechRecognizer.isRecognitionAvailable(Platform.context)) {
            AlmaPipe(reader)
        } else {
            ComputerPipe(reader)
        }
    }
}

/** 16 kHz mono 16-bit PCM as a WAV file. */
fun wavOf(pcm: ByteArray, rate: Int = Rescorer.RATE): ByteArray =
    ByteBuffer.allocate(44 + pcm.size).order(ByteOrder.LITTLE_ENDIAN).apply {
        put("RIFF".toByteArray()); putInt(36 + pcm.size); put("WAVE".toByteArray())
        put("fmt ".toByteArray()); putInt(16)
        putShort(1); putShort(1) // PCM, one channel
        putInt(rate); putInt(rate * 2); putShort(2); putShort(16)
        put("data".toByteArray()); putInt(pcm.size); put(pcm)
    }.array()

/** Keeps the whole recording and has the computer read it at the end:
 *  its recognizers do better with all of a sentence than with its parts. */
class ComputerReader(
    private val transcribe: suspend (ByteArray) -> String = { wav ->
        val api = ComputerSpeech.api ?: throw IllegalStateException("Not connected to the computer.")
        // A gateway that hangs leaves time for the computer's own service.
        val dual = try {
            withTimeoutOrNull(DUAL_MS) { api.transcribeDualTrack(wav) }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            Log.app.info("dictation: both tracks failed: ${e.message}")
            null
        }
        dual ?: api.transcribe(wav)
    },
    private val log: (String) -> Unit = { Log.app.error(it) },
) : Rereader {
    override val name = "the computer"
    override val limitMs = LIMIT_MS
    override val settledSoFar = ""
    override val late: String? = null
    override var onSettled: ((String) -> Unit)? = null
    @Volatile override var failure: String? = null
        private set

    private val lock = Any()
    private var pcm = ByteArrayOutputStream()

    override val tailSeconds: Double get() = synchronized(lock) { pcm.size() } / 2.0 / Rescorer.RATE

    override fun begin() {}

    override fun take(samples: ShortArray, count: Int) {
        synchronized(lock) {
            for (i in 0 until count) {
                val v = samples[i].toInt()
                pcm.write(v)
                pcm.write(v shr 8)
            }
        }
    }

    override suspend fun finish(): String? {
        val audio = synchronized(lock) { pcm.toByteArray() }
        // A slip of the finger: nothing to send.
        if (audio.size < Rescorer.RATE * 2 / 5) return null
        // Until it answers: a wait given up on is a failure too.
        failure = ComputerSpeech.FAILED
        return try {
            val text = withTimeoutOrNull(limitMs) { transcribe(wavOf(audio)).trim() }
            if (text != null) failure = null
            text?.takeIf { Rescorer.hasWords(it) }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            log("dictation: the computer didn't transcribe: ${e.message}")
            null
        }
    }

    override fun stop() {
        synchronized(lock) { pcm = ByteArrayOutputStream() }
    }

    companion object {
        /** A long recording over the relay, read by a cloud model, takes
         *  this long at worst; the words from the phone wait on it. */
        const val LIMIT_MS = 45_000L
        private const val DUAL_MS = 30_000L
    }
}

/** The microphone alone, for the computer to read. */
class ComputerPipe(private val reader: ComputerReader) : DictationPipe {
    private val mic = MicTap()
    override val settleMs: Long get() = reader.limitMs + 1_000
    override val failure: String? get() = reader.failure

    override suspend fun start(onText: (String) -> Unit, onLevel: (Double) -> Unit, onError: (String) -> Unit) {
        mic.start(onLevel) { buf, n -> reader.take(buf, n) }
    }

    override suspend fun finish(): String? {
        mic.stop()
        return reader.finish()
    }

    override fun stop() {
        mic.stop()
        reader.stop()
    }
}
