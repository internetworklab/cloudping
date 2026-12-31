import { createExecutionContext, waitOnExecutionContext, env } from 'cloudflare:test';
import { describe, expect, it } from 'vitest';
import { createMimeMessage } from 'mimetext';
import worker, { encodeBase64Utf8, plainTextPart, readableUpstreamText, sanitizePlainText } from '../src';

describe('plain-text email rendering', () => {
	it('removes ANSI controls without damaging Unicode text', () => {
		const text = sanitizePlainText('\x1b[31m中文🙂\x1b[0m\x1b]0;title\x07\r\nnext');
		expect(text).toBe('中文🙂\nnext');
	});

	it.each(['text/html', 'application/json', ''])('rejects non-plain upstream type %s', (contentType) => {
		const response = new Response('<table>raw</table>', { status: 200, headers: contentType ? { 'Content-Type': contentType } : undefined });
		if (contentType === '') response.headers.delete('Content-Type');
		const text = readableUpstreamText(response, '<table>raw</table>');
		expect(text).toContain('unsupported response');
		expect(text).not.toContain('<table>');
	});

	it('does not expose JSON or ANSI even when an edge labels it plain text', () => {
		const json = readableUpstreamText(new Response('', { headers: { 'Content-Type': 'text/plain' } }), '{"err":"bad"}');
		expect(json).not.toContain('{');
		const ansi = readableUpstreamText(new Response('', { headers: { 'Content-Type': 'text/plain' } }), '\x1b[31mError\x1b[0m');
		expect(ansi).toBe('Error');
	});

	it('round-trips Unicode through a Base64 MIME body', () => {
		const original = '中文🙂\nplain text';
		const part = plainTextPart(original);
		expect(part.contentType).toBe('text/plain');
		expect(part.encoding).toBe('base64');
		const binary = atob(part.data.replace(/\s/g, ''));
		const bytes = Uint8Array.from(binary, (char) => char.charCodeAt(0));
		expect(new TextDecoder().decode(bytes)).toBe(original);
		expect(encodeBase64Utf8(original)).toBe(part.data);

		const msg = createMimeMessage();
		msg.setSender({ name: 'CloudPing', addr: 'cli@example.com' });
		msg.setRecipient('user@example.com');
		msg.setSubject('Result');
		msg.addMessage(part);
		const raw = msg.asRaw();
		expect(raw).toContain('Content-Type: text/plain; charset=UTF-8');
		expect(raw).toContain('Content-Transfer-Encoding: base64');
		expect(raw).not.toContain('text/html');
	});
});

describe('fetch handler', () => {
	it('returns Not Found instead of the old template response', async () => {
		const request = new Request<unknown, IncomingRequestCfProperties>('http://example.com/message');
		const ctx = createExecutionContext();
		const response = await worker.fetch(request, env, ctx);
		await waitOnExecutionContext(ctx);
		expect(response.status).toBe(404);
		expect(await response.text()).toBe('Not Found');
	});
});
