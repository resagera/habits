package ru.resager.habitstv;

import android.app.Activity;
import android.app.PendingIntent;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.content.pm.PackageInfo;
import android.content.pm.PackageInstaller;
import android.net.Uri;
import android.os.Build;
import android.provider.Settings;

import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.security.MessageDigest;

/**
 * Обновление приложения с компьютера, где живёт медиатека.
 *
 * Зачем: APK ставят на приставку руками, и однажды поставленная сборка
 * остаётся там навсегда — про новую никто не узнаёт. Рядом с APK медиаагент
 * раздаёт `app/habits-tv.json` (его пишет build.sh по готовому APK), приложение
 * сверяет свой versionCode с тем, что в файле, и предлагает обновиться.
 *
 * Ставим через PackageInstaller, а не Intent с file://: сессии не нужен ни
 * ContentProvider, ни права на чужой файл, и APK можно лить прямо из сети в
 * сессию — на приставке с 8 ГБ памяти это ещё и экономит место.
 *
 * Подписывать сборки нужно тем же ключом (~/.config/habits-tv/release.jks):
 * обновление с другой подписью система поверх не поставит.
 */
final class Updater {
    /** Куда PackageInstaller отвечает про ход установки. */
    static final String ACTION_STATUS = "ru.resager.habitstv.INSTALL_STATUS";

    private static final int CONNECT_MS = 5000;
    private static final int READ_MS = 15000;
    /** Файл с версией крошечный; больше читать нечего, а так не утянем APK по ошибке. */
    private static final int JSON_LIMIT = 8192;

    private Updater() {
    }

    /** Что выложено на компьютере. */
    static final class Info {
        final int code;
        final String name;
        final long size;
        final String sha256;

        Info(int code, String name, long size, String sha256) {
            this.code = code;
            this.name = name;
            this.size = size;
            this.sha256 = sha256;
        }

        String human() {
            String size = this.size > 0 ? " · " + (this.size + 512) / 1024 + " КБ" : "";
            return "версия " + name + size;
        }
    }

    interface Check {
        /** Выложена сборка новее установленной. */
        void found(Info info);

        /** Обновляться не нужно или не вышло проверить; текст — только для ручной проверки. */
        void none(String text);
    }

    interface Progress {
        void step(String text);

        void failed(String text);
    }

    // --- версия установленного приложения ---

    @SuppressWarnings("deprecation")
    static int myCode(Context c) {
        try {
            PackageInfo pi = c.getPackageManager().getPackageInfo(c.getPackageName(), 0);
            return Build.VERSION.SDK_INT >= Build.VERSION_CODES.P
                    ? (int) pi.getLongVersionCode() : pi.versionCode;
        } catch (Exception e) {
            return 0;
        }
    }

    /** Имя версии берём у самого APK, а не из константы: иначе оно разъедется с build.gradle. */
    static String myName(Context c) {
        try {
            String name = c.getPackageManager().getPackageInfo(c.getPackageName(), 0).versionName;
            return name == null ? "?" : name;
        } catch (Exception e) {
            return "?";
        }
    }

    // --- проверка ---

    /**
     * Спрашивает у медиаагента, что выложено. Автоматическую проверку молчаливо
     * бросаем при любой ошибке: компьютер может быть просто выключен, и ругаться
     * на это каждый запуск незачем.
     */
    static void check(Activity a, boolean manual, Check cb) {
        final String url = fileUrl(MainActivity.savedUrl(a), "habits-tv.json");
        new Thread(() -> {
            String error = null;
            Info info = null;
            try {
                info = parse(fetchText(url));
            } catch (Exception e) {
                error = reason(e);
            }
            final Info found = info;
            final String err = error;
            final int mine = myCode(a);
            a.runOnUiThread(() -> {
                if (found != null && found.code > mine) {
                    cb.found(found);
                } else if (!manual) {
                    cb.none(null);
                } else if (err != null) {
                    cb.none("Не удалось проверить: " + err);
                } else {
                    cb.none("Установлена последняя версия (" + myName(a) + ")");
                }
            });
        }, "habits-tv-check").start();
    }

    // --- установка ---

    /**
     * Качает APK прямо в сессию установщика и отдаёт её системе. Контрольная
     * сумма сверяется до commit: оборванная закачка иначе дойдёт до диалога
     * установки и упадёт там невнятной ошибкой.
     */
    static void install(Activity a, Info info, Progress p) {
        if (!installAllowed(a, p)) {
            return;
        }
        final String url = fileUrl(MainActivity.savedUrl(a), "habits-tv.apk");
        final BroadcastReceiver status = new BroadcastReceiver() {
            @Override
            public void onReceive(Context c, Intent i) {
                int st = i.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE);
                if (st == PackageInstaller.STATUS_PENDING_USER_ACTION) {
                    Intent confirm = i.getParcelableExtra(Intent.EXTRA_INTENT);
                    if (confirm != null) {
                        confirm.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
                        a.startActivity(confirm);
                        p.step("Подтвердите установку кнопкой OK на пульте");
                    }
                    return;   // сессия ещё жива, ответ придёт ещё раз
                }
                try {
                    a.unregisterReceiver(this);
                } catch (Exception ignored) {
                }
                if (st == PackageInstaller.STATUS_SUCCESS) {
                    // до этого места обычно не доходим: своё же обновление
                    // убивает процесс сразу после установки
                    p.step("Обновлено");
                } else {
                    String msg = i.getStringExtra(PackageInstaller.EXTRA_STATUS_MESSAGE);
                    p.failed("Установка не прошла" + (msg == null ? "" : ": " + msg));
                }
            }
        };
        registerStatus(a, status);

        new Thread(() -> {
            PackageInstaller pi = a.getPackageManager().getPackageInstaller();
            int session = -1;
            boolean committed = false;
            try {
                PackageInstaller.SessionParams params =
                        new PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL);
                if (info.size > 0) {
                    params.setSize(info.size);
                }
                session = pi.createSession(params);
                PackageInstaller.Session s = pi.openSession(session);
                try {
                    MessageDigest md = MessageDigest.getInstance("SHA-256");
                    HttpURLConnection c = open(url);
                    try (InputStream in = c.getInputStream();
                         OutputStream out = s.openWrite("habits-tv.apk", 0, info.size > 0 ? info.size : -1)) {
                        byte[] buf = new byte[1 << 16];
                        long done = 0;
                        int shown = -1;
                        for (int n; (n = in.read(buf)) > 0; ) {
                            out.write(buf, 0, n);
                            md.update(buf, 0, n);
                            done += n;
                            if (info.size > 0) {
                                int pct = (int) (done * 100 / info.size);
                                if (pct != shown) {
                                    shown = pct;
                                    final int show = pct;
                                    a.runOnUiThread(() -> p.step("Скачивание… " + show + "%"));
                                }
                            }
                        }
                        s.fsync(out);
                    } finally {
                        c.disconnect();
                    }
                    if (info.sha256 != null && !info.sha256.isEmpty()
                            && !hex(md.digest()).equalsIgnoreCase(info.sha256)) {
                        throw new IOException("файл скачался с ошибкой (sha256 не совпал)");
                    }
                    a.runOnUiThread(() -> p.step("Установка…"));
                    s.commit(statusSender(a).getIntentSender());
                    committed = true;
                } finally {
                    s.close();
                }
            } catch (Exception e) {
                if (session >= 0 && !committed) {
                    try {
                        pi.abandonSession(session);
                    } catch (Exception ignored) {
                    }
                }
                try {
                    a.unregisterReceiver(status);
                } catch (Exception ignored) {
                }
                final String why = reason(e);
                a.runOnUiThread(() -> p.failed("Не удалось обновить: " + why));
            }
        }, "habits-tv-install").start();
    }

    /**
     * Android 8+ ставит APK только с разрешения «установка из этого источника».
     * Экран разрешения есть не на всякой приставке — тогда остаётся сказать,
     * где его искать, и ставить обновление по ссылке в браузере, как в первый раз.
     */
    private static boolean installAllowed(Activity a, Progress p) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O
                || a.getPackageManager().canRequestPackageInstalls()) {
            return true;
        }
        Intent i = new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                Uri.parse("package:" + a.getPackageName()));
        if (i.resolveActivity(a.getPackageManager()) != null) {
            p.step("Разрешите «Habits TV» установку приложений и нажмите «Обновить» снова");
            a.startActivity(i);
        } else {
            p.failed("Нет разрешения на установку приложений. Настройки → Безопасность →"
                    + " «Неизвестные источники» для «Habits TV», затем «Обновить» снова");
        }
        return false;
    }

    private static PendingIntent statusSender(Context c) {
        Intent i = new Intent(ACTION_STATUS).setPackage(c.getPackageName());
        int flags = PendingIntent.FLAG_UPDATE_CURRENT;
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            // установщик дописывает в интент свой статус — значит, менять его можно
            flags |= PendingIntent.FLAG_MUTABLE;
        }
        return PendingIntent.getBroadcast(c, 0, i, flags);
    }

    private static void registerStatus(Activity a, BroadcastReceiver r) {
        IntentFilter f = new IntentFilter(ACTION_STATUS);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            // ответ идёт внутри приложения; наружу открывать нечего
            a.registerReceiver(r, f, Context.RECEIVER_NOT_EXPORTED);
        } else {
            a.registerReceiver(r, f);
        }
    }

    // --- мелочи ---

    /** Адрес файла рядом со страницей: http://192.168.0.79/tv/ → …/tv/app/habits-tv.json */
    static String fileUrl(String saved, String name) {
        return (saved.endsWith("/") ? saved : saved + "/") + "app/" + name;
    }

    private static Info parse(String body) throws Exception {
        JSONObject o = new JSONObject(body);
        int code = o.getInt("versionCode");
        if (code <= 0) {
            throw new IOException("нет versionCode");
        }
        return new Info(code, o.optString("versionName", String.valueOf(code)),
                o.optLong("size", 0), o.optString("sha256", ""));
    }

    private static String fetchText(String url) throws IOException {
        HttpURLConnection c = open(url);
        try (InputStream in = c.getInputStream()) {
            ByteArrayOutputStream buf = new ByteArrayOutputStream();
            byte[] chunk = new byte[1024];
            for (int n; (n = in.read(chunk)) > 0 && buf.size() < JSON_LIMIT; ) {
                buf.write(chunk, 0, n);
            }
            return buf.toString("UTF-8");
        } finally {
            c.disconnect();
        }
    }

    private static HttpURLConnection open(String url) throws IOException {
        HttpURLConnection c = (HttpURLConnection) new URL(url).openConnection();
        c.setConnectTimeout(CONNECT_MS);
        c.setReadTimeout(READ_MS);
        c.setRequestProperty("Cache-Control", "no-cache");
        int code = c.getResponseCode();
        if (code != HttpURLConnection.HTTP_OK) {
            c.disconnect();
            throw new IOException("ответ " + code);
        }
        return c;
    }

    private static String hex(byte[] b) {
        StringBuilder sb = new StringBuilder(b.length * 2);
        for (byte x : b) {
            sb.append(Character.forDigit((x >> 4) & 0xf, 16)).append(Character.forDigit(x & 0xf, 16));
        }
        return sb.toString();
    }

    /** Текст ошибки для телевизора: класс исключения на экране ничего не объясняет. */
    private static String reason(Exception e) {
        String msg = e.getMessage();
        return msg == null || msg.isEmpty() ? e.getClass().getSimpleName() : msg;
    }
}
