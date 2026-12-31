// What the backend takes of one file (maxUploadBytes in events.go), and nginx of one request
// (client_max_body_size 30m in nginx.conf, less some room for the form around the files)
const MB = 1024 * 1024;
const MAX_FILE_MB = 25;
const MAX_TOTAL_MB = 29;

// Why these files can't be uploaded, or null. Said before anything is sent: a server that refuses an upload half way
// often just ends the connection, and then the browser can't tell why
export function uploadProblem(files: File[]): string | null {
    const large = files.find((file) => file.size > MAX_FILE_MB * MB);
    if (large) return `${large.name} ist grösser als ${MAX_FILE_MB} MB`;
    const total = files.reduce((sum, file) => sum + file.size, 0);
    if (total > MAX_TOTAL_MB * MB) {
        return `Die Dateien sind zusammen zu gross (${(total / MB).toFixed(1)} MB, höchstens ${MAX_TOTAL_MB} MB auf einmal). Speichere sie in mehreren Schritten.`;
    }
    return null;
}
