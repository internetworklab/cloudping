export class NDJSONParser {
  private buffer = "";

  push(chunk: string): unknown[] {
    this.buffer += chunk;
    const values: unknown[] = [];
    let newline = this.buffer.indexOf("\n");
    while (newline >= 0) {
      const line = this.buffer.slice(0, newline).replace(/\r$/, "");
      this.buffer = this.buffer.slice(newline + 1);
      if (line.trim()) values.push(JSON.parse(line));
      newline = this.buffer.indexOf("\n");
    }
    return values;
  }

  end(): unknown[] {
    const line = this.buffer.replace(/\r$/, "");
    this.buffer = "";
    return line.trim() ? [JSON.parse(line)] : [];
  }
}

export type TokenObject = { content: string };

// These transforms are also used by the independent IP and MRT NDJSON APIs.
export class LineTokenizer extends TransformStream<string, TokenObject> {
  constructor() {
    let buffer = "";
    super({
      transform(chunk, controller) {
        buffer += chunk;
        let newline = buffer.indexOf("\n");
        while (newline >= 0) {
          controller.enqueue({ content: buffer.slice(0, newline).replace(/\r$/, "") });
          buffer = buffer.slice(newline + 1);
          newline = buffer.indexOf("\n");
        }
      },
      flush(controller) {
        if (buffer) controller.enqueue({ content: buffer.replace(/\r$/, "") });
      },
    });
  }
}

export class JSONLineDecoder extends TransformStream<TokenObject, unknown> {
  constructor() {
    super({
      transform(chunk, controller) {
        if (chunk.content.trim()) controller.enqueue(JSON.parse(chunk.content));
      },
    });
  }
}
