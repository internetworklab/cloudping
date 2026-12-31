import { EmailMessage } from 'cloudflare:email';
import { createMimeMessage } from 'mimetext';

export function sanitizePlainText(value: string): string {
	return value
		.replace(/\x1b\[[0-?]*[ -/]*[@-~]/g, '')
		.replace(/\x1b\][\s\S]*?(?:\x07|\x1b\\|$)/g, '')
		.replace(/\x1b[P^_][\s\S]*?(?:\x1b\\|$)/g, '')
		.replace(/\x1b[()*/+][A-Za-z0-9]/g, '')
		.replace(/\x1b[0-~]/g, '')
		.replace(/\r\n?/g, '\n')
		.replace(/[\x00-\x08\x0b\x0c\x0e-\x1f\x7f-\x9f]/g, '');
}

export function readableUpstreamText(response: Response, body: string): string {
	const contentType = (response.headers.get('Content-Type') ?? '').toLowerCase();
	if (!contentType.startsWith('text/plain')) {
		return `CloudPing mail command returned an unsupported response (HTTP ${response.status}). No rich-text content was forwarded.`;
	}
	const text = sanitizePlainText(body);
	if (/^\s*\{\s*"(?:err|error)"\s*:/.test(text) || /^\s*<(?:!doctype|html|table|pre|body)\b/i.test(text)) {
		return `CloudPing mail command returned an invalid response (HTTP ${response.status}). No raw markup was forwarded.`;
	}
	return text.trim() === '' ? '(no output)' : text;
}

export function encodeBase64Utf8(value: string): string {
	const bytes = new TextEncoder().encode(value);
	let binary = '';
	for (let offset = 0; offset < bytes.length; offset += 0x8000) {
		binary += String.fromCharCode(...bytes.subarray(offset, offset + 0x8000));
	}
	const encoded = btoa(binary);
	return encoded.match(/.{1,76}/g)?.join('\r\n') ?? '';
}

export function plainTextPart(value: string) {
	return {
		contentType: 'text/plain',
		data: encodeBase64Utf8(value),
		encoding: 'base64' as const,
		charset: 'UTF-8',
	};
}

export default {
	async email(message, env, ctx) {
		const serviceTokenId = await env['TUI_SERVICE_TOKEN_ID'].get();
		const serviceTokenSecret = await env['TUI_SERVICE_TOKEN_SECRET'].get();
		const upstreamMail2HTTPAPI = env.UPSTREAM_MAIL_API_URL;
		const senderOfReply = env.REPLY_SENDER_EMAIL;
		const nameOfSender = env.REPLY_SENDER_NAME;

		let upstreamText: string;
		try {
			const upstreamResponse = await fetch(upstreamMail2HTTPAPI, {
				method: 'POST',
				body: message.raw,
				headers: {
					'Content-Type': message.headers.get('Content-Type') ?? '',
					'CF-Access-Client-Id': serviceTokenId,
					'CF-Access-Client-Secret': serviceTokenSecret,
				},
			});
			upstreamText = readableUpstreamText(upstreamResponse, await upstreamResponse.text());
		} catch {
			upstreamText = 'CloudPing mail command could not be reached. Please try again later.';
		}

		const subjectOfReply = 'Re: ' + message.headers.get('Subject');
		const msg = createMimeMessage();
		msg.setHeader('In-Reply-To', message.headers.get('Message-ID') ?? '');
		msg.setSender({ name: nameOfSender, addr: senderOfReply });
		msg.setRecipient(message.from);
		msg.setSubject(subjectOfReply);
		msg.addMessage(plainTextPart(upstreamText));

		const replyMessage = new EmailMessage(senderOfReply, message.from, msg.asRaw());
		await message.reply(replyMessage);
	},
	async fetch(request, env, ctx): Promise<Response> {
		return new Response('Not Found', { status: 404 });
	},
} satisfies ExportedHandler<Env>;