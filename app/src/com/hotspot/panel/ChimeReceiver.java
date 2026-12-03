package com.hotspot.panel;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.media.AudioManager;
import android.media.ToneGenerator;
import android.os.Handler;
import android.os.Looper;
import android.speech.tts.TextToSpeech;
import android.speech.tts.UtteranceProgressListener;
import android.util.Log;

import java.util.Locale;

/**
 * 整点报时的发声端。
 *
 * 模块（hotspotd）用 `am broadcast -a com.hotspot.panel.CHIME -p com.hotspot.panel
 * --es text "现在时间 12 点整" --ez tick true --ez speak true` 触发，
 * 这里用 ToneGenerator 出「滴—哒」两声，再用系统 TTS 把时间念出来。
 *
 * 没有装 App 时模块会退回 tinyplay / 通知音，所以这个类是「更响、能念时间」的那一档，
 * 不是唯一发声途径。
 */
public class ChimeReceiver extends BroadcastReceiver {

    public static final String ACTION = "com.hotspot.panel.CHIME";
    private static final String TAG = "hotspot-chime";

    @Override
    public void onReceive(Context context, Intent intent) {
        if (intent == null || !ACTION.equals(intent.getAction())) {
            return;
        }
        String text = intent.getStringExtra("text");
        boolean tick = intent.getBooleanExtra("tick", true);
        boolean speak = intent.getBooleanExtra("speak", true) && text != null && text.length() > 0;
        float rate = intent.getFloatExtra("rate", 0.95f);
        Log.i(TAG, "收到播报：tick=" + tick + " speak=" + speak + " rate=" + rate + " 文字=" + text);
        if (rate < 0.6f) rate = 0.6f;
        if (rate > 1.5f) rate = 1.5f;

        final PendingResult pending = goAsync();
        final Context app = context.getApplicationContext();
        final Handler ui = new Handler(Looper.getMainLooper());

        // 单次报时最多占住广播 8 秒，超时一定放手，避免拖垮广播队列
        final boolean[] finished = new boolean[]{false};
        Runnable finishOnce = () -> {
            synchronized (finished) {
                if (finished[0]) {
                    return;
                }
                finished[0] = true;
            }
            try {
                pending.finish();
            } catch (Throwable ignore) {
                // 已经 finish 过就会抛，忽略
            }
        };
        ui.postDelayed(finishOnce, 8000);

        if (tick) {
            playTick(ui);
        }

        if (!speak) {
            // 不念时间就等滴答声播完再放手
            ui.postDelayed(finishOnce, tick ? 450 : 0);
            return;
        }
        speakTime(app, ui, text, rate, finishOnce);
    }

    /** 两声短促的「滴—哒」，走媒体流，静音音乐也不会完全没声。 */
    private static void playTick(Handler ui) {
        final ToneGenerator[] tg = new ToneGenerator[1];
        try {
            tg[0] = new ToneGenerator(AudioManager.STREAM_MUSIC, 92);
            tg[0].startTone(ToneGenerator.TONE_PROP_BEEP, 110);
        } catch (Throwable t) {
            Log.w(TAG, "滴答音初始化失败", t);
            return;
        }
        ui.postDelayed(() -> {
            try {
                if (tg[0] != null) {
                    tg[0].startTone(ToneGenerator.TONE_PROP_BEEP2, 110);
                }
            } catch (Throwable ignore) {
            }
        }, 95);
        ui.postDelayed(() -> {
            try {
                if (tg[0] != null) {
                    tg[0].release();
                    tg[0] = null;
                }
            } catch (Throwable ignore) {
            }
        }, 420);
    }

    /** 用系统 TTS 念一句中文；没有引擎或没有中文数据时安静失败，只保留滴答。 */
    private static void speakTime(Context ctx, Handler ui, String text, float rate, Runnable finishOnce) {
        final TextToSpeech[] ref = new TextToSpeech[1];

        TextToSpeech.OnInitListener init = status -> {
            TextToSpeech tts = ref[0];
            if (tts == null) {
                ui.post(finishOnce);
                return;
            }
            if (status != TextToSpeech.SUCCESS) {
                Log.w(TAG, "TTS 初始化失败：" + status);
                shutdown(ref);
                ui.post(finishOnce);
                return;
            }
            int lang = tts.setLanguage(new Locale("zh", "CN"));
            if (lang == TextToSpeech.LANG_MISSING_DATA || lang == TextToSpeech.LANG_NOT_SUPPORTED) {
                lang = tts.setLanguage(Locale.getDefault());
            }
            if (lang == TextToSpeech.LANG_MISSING_DATA || lang == TextToSpeech.LANG_NOT_SUPPORTED) {
                Log.w(TAG, "TTS 没有可用语言包，只响滴答");
                shutdown(ref);
                ui.post(finishOnce);
                return;
            }
            try {
                tts.setSpeechRate(rate);
            } catch (Throwable ignore) {
            }
            try {
                tts.speak(text, TextToSpeech.QUEUE_FLUSH, null, "chime");
            } catch (Throwable t) {
                Log.w(TAG, "TTS 朗读失败", t);
                shutdown(ref);
                ui.post(finishOnce);
            }
        };

        try {
            ref[0] = new TextToSpeech(ctx, init);
        } catch (Throwable t) {
            Log.w(TAG, "TTS 构造失败", t);
            ui.post(finishOnce);
            return;
        }

        ref[0].setOnUtteranceProgressListener(new UtteranceProgressListener() {
            @Override
            public void onStart(String utteranceId) {
            }

            @Override
            public void onDone(String utteranceId) {
                shutdown(ref);
                ui.post(finishOnce);
            }

            @Override
            @Deprecated
            public void onError(String utteranceId) {
                shutdown(ref);
                ui.post(finishOnce);
            }

            @Override
            public void onError(String utteranceId, int errorCode) {
                shutdown(ref);
                ui.post(finishOnce);
            }
        });
    }

    private static void shutdown(TextToSpeech[] ref) {
        try {
            if (ref[0] != null) {
                ref[0].stop();
                ref[0].shutdown();
                ref[0] = null;
            }
        } catch (Throwable ignore) {
        }
    }
}
