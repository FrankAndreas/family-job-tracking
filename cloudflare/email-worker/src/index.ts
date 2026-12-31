import { EmailMessage } from 'cloudflare:email';
import { buildNotice } from './notice';

export interface Env {
    APP_URL: string;
    INBOUND_SECRET: string;
    CF_ACCESS_CLIENT_ID: string;
    CF_ACCESS_CLIENT_SECRET: string;
    // Optional: a verified Email Routing destination that gets the mail when the app can't take it
    FALLBACK_ADDRESS?: string;
    // send_email binding (wrangler.toml) for a note to the fallback address about why it got the mail
    NOTIFY?: { send(message: EmailMessage): Promise<unknown> };
}

// The parts of Cloudflare's ForwardableEmailMessage the worker uses
export interface InboundMessage {
    readonly from: string;
    readonly to: string;
    readonly raw: ReadableStream<Uint8Array>;
    readonly rawSize: number;
    readonly headers: Headers;
    setReject(reason: string): void;
    forward(rcptTo: string, headers?: Headers): Promise<unknown>;
}

/** Tell the fallback address why it got the mail; the mail itself is forwarded already, so this may fail. */
async function notify(message: InboundMessage, env: Env, to: string, reason: string): Promise<void> {
    if (!env.NOTIFY) return;
    try {
        const raw = buildNotice({
            from: message.to,
            to,
            reason,
            originalFrom: message.from,
            originalSubject: message.headers.get('subject') ?? '',
            appUrl: env.APP_URL,
        });
        await env.NOTIFY.send(new EmailMessage(message.to, to, raw));
    } catch (error) {
        console.warn(`Hinweis an ${to} nicht gesendet: ${String(error)}`);
    }
}

// What the sender reads in the bounce, perhaps a company: no details of the app. ASCII, as an SMTP answer has to be
const NOT_DELIVERED = 'Die Mail konnte nicht zugestellt werden. Bitte versuchen Sie es spaeter nochmals.';
const TOO_LARGE = 'Die Mail ist zu gross (hoechstens 25 MB).';

/**
 * The app couldn't take the mail: forward it to the fallback address if there is one,
 * otherwise reject it, so the sender gets a bounce instead of the mail being lost silently.
 * The reason goes to the fallback address or into the worker's log, never to the sender.
 */
async function giveUp(message: InboundMessage, env: Env, reason: string, bounce = NOT_DELIVERED): Promise<void> {
    if (env.FALLBACK_ADDRESS) {
        try {
            await message.forward(env.FALLBACK_ADDRESS, new Headers({ 'X-Family-Jobs-Error': reason }));
            await notify(message, env, env.FALLBACK_ADDRESS, reason);
            return;
        } catch (error) {
            reason = `${reason}; Weiterleitung fehlgeschlagen: ${String(error)}`;
        }
    }
    console.error(`Mail abgewiesen: ${reason}`);
    message.setReject(bounce);
}

/** Post the raw mail to the app; if it doesn't accept it, give up on it (see giveUp). */
export async function deliver(message: InboundMessage, env: Env, fetchImpl: typeof fetch = fetch): Promise<void> {
    if (!env.APP_URL) {
        await giveUp(message, env, 'Family Job Tracking: APP_URL ist im Worker nicht gesetzt');
        return;
    }
    const body = await new Response(message.raw).arrayBuffer();
    let response: Response;
    try {
        response = await fetchImpl(`${env.APP_URL.replace(/\/+$/, '')}/api/inbound`, {
            method: 'POST',
            headers: {
                'Content-Type': 'message/rfc822',
                'X-Inbound-Secret': env.INBOUND_SECRET,
                // A BCC'd +tag address appears in no header, only in the envelope
                'X-Envelope-To': message.to,
                'CF-Access-Client-Id': env.CF_ACCESS_CLIENT_ID,
                'CF-Access-Client-Secret': env.CF_ACCESS_CLIENT_SECRET,
            },
            body,
            // Cloudflare Access answers a bad service token with a redirect to its login page
            redirect: 'manual',
        });
    } catch (error) {
        await giveUp(message, env, `Family Job Tracking nicht erreichbar: ${String(error)}`);
        return;
    }
    if (!response.ok) {
        await giveUp(
            message,
            env,
            `Family Job Tracking hat die Mail nicht angenommen (HTTP ${response.status})`,
            response.status === 413 ? TOO_LARGE : NOT_DELIVERED,
        );
    }
}

export default {
    async email(message: InboundMessage, env: Env): Promise<void> {
        await deliver(message, env);
    },
};
