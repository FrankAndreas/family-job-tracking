import { useEffect, useState } from 'react';
import api, { errorMessage } from '../../api';
import { useToast } from '../../ToastContext';
import type { CalendarLink } from '../../types';
import { BUTTON, BUTTON_SECONDARY, CARD, INPUT } from '../../ui';

const MINE = '/api/me/calendar';

// Interviews and trial days in the phone's calendar: a secret link per person, as calendar apps can't log in
export default function CalendarCard() {
    const toast = useToast();
    const [link, setLink] = useState<CalendarLink | null>(null);
    const [busy, setBusy] = useState(false);

    useEffect(() => {
        api.get<CalendarLink>(MINE).then(
            (res) => setLink(res.data),
            (err) => toast(errorMessage(err)),
        );
    }, [toast]);

    const change = async (method: 'post' | 'delete', question?: string) => {
        if (question && !window.confirm(question)) return;
        setBusy(true);
        try {
            setLink((await api[method]<CalendarLink>(MINE)).data);
        } catch (err) {
            toast(errorMessage(err));
        } finally {
            setBusy(false);
        }
    };

    const address = link?.path ? window.location.origin + link.path : null;

    const copy = () => {
        // The clipboard API only exists on https (or localhost)
        if (!address || !navigator.clipboard) {
            toast('Kopieren nicht möglich – bitte von Hand markieren');
            return;
        }
        navigator.clipboard.writeText(address).then(
            () => toast('Link kopiert', 'success'),
            () => toast('Kopieren nicht möglich – bitte von Hand markieren'),
        );
    };

    return (
        <section className={`${CARD} space-y-3`}>
            <h2 className="text-lg font-bold">Termine im Kalender</h2>
            <p className="text-sm text-muted">
                Vorstellungsgespräche und Schnuppertage erscheinen im Kalender auf deinem Handy: Trag sie bei der Bewerbung
                als Ereignis ein, auch im Voraus. Das Ende kennt die App nicht, darum dauert jeder Termin dort eine Stunde.
            </p>
            {link && !address && (
                <button type="button" disabled={busy} onClick={() => change('post')} className={BUTTON}>
                    Link erstellen
                </button>
            )}
            {link && address && (
                <>
                    <label className="block text-sm">
                        <span className="mb-1 block text-muted">Dein Kalender-Link</span>
                        <input readOnly value={address} onFocus={(e) => e.target.select()} className={INPUT} />
                    </label>
                    {!link.outside && (
                        <p className="text-sm text-muted">
                            Dieser Link geht nur zu Hause. Damit der Kalender auch unterwegs neue Termine holt, öffne diese
                            Seite über die Adresse für unterwegs und abonniere den Link von dort.
                        </p>
                    )}
                    <p className="text-sm text-muted">
                        Wer den Link hat, sieht Firma, Art, Ort und Zeit der Termine ohne Anmeldung. Gib ihn nicht weiter.
                        Google Kalender nimmt ihn am Computer unter „Weitere Kalender“ → „Per URL“.
                    </p>
                    <div className="flex flex-wrap gap-2">
                        <a href={address.replace(/^https?:/, 'webcal:')} className={BUTTON}>
                            Auf diesem Gerät abonnieren
                        </a>
                        <button type="button" onClick={copy} className={BUTTON_SECONDARY}>
                            Kopieren
                        </button>
                        <button
                            type="button"
                            disabled={busy}
                            onClick={() => change('post', 'Einen neuen Link erstellen? Der bisherige geht dann nicht mehr.')}
                            className={BUTTON_SECONDARY}
                        >
                            Neuer Link
                        </button>
                        <button
                            type="button"
                            disabled={busy}
                            onClick={() => change('delete', 'Den Kalender-Link ausschalten? Er geht dann nicht mehr.')}
                            className={BUTTON_SECONDARY}
                        >
                            Ausschalten
                        </button>
                    </div>
                </>
            )}
        </section>
    );
}
