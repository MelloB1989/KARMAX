/*
 * The files of the made-up fleet, and the store they lie in. The store is this server as
 * well, under /store/: it takes a PUT with a link that ends, as S3 does, and checks the sum.
 */
import { createHash, randomBytes } from 'node:crypto';

export function createFiles({ max_bytes = 50_000_000, max_per_message = 10, types, linkMs = 900_000 } = {}) {
  const all = new Map();
  const facts = ({ id, name, size, type }) => ({ id, name, size, type });
  const refuse = (status, error) => ({ status, body: { error } });
  const link = (file, host, verb) => {
    const key = randomBytes(8).toString('hex');
    const until = Date.now() + files.linkMs;
    file.links.set(key, { verb, until });
    return { url: `http://${host}/store/${file.id}?key=${key}`, expires: new Date(until).toISOString() };
  };

  const files = {
    all,
    linkMs,
    /** The store cannot be reached. */
    away: false,
    /** So many PUTs are cut in the middle, or answered with this status. */
    cut: 0,
    puts: [],
    offer: { max_bytes, max_per_message, ...(types ? { types } : {}) },

    /** { status, body } for what is under /v1/files. */
    route(method, path, url, body, host) {
      if (files.away) return refuse(503, 'the store cannot be reached');
      if (path === '/v1/files' && method === 'POST') {
        const { name, size, type, sha256, chat } = body;
        if (!name || !(size >= 0) || !/^[0-9a-f]{64}$/.test(sha256 ?? '') || typeof chat !== 'string') return refuse(400, 'name, size, sha256 or chat is missing');
        if (size > max_bytes) return refuse(413, 'too large');
        if (types && !types.includes(type)) return refuse(415, 'not this type');
        const file = { id: `file-${randomBytes(6).toString('hex')}`, name, size, type, sha256, chat, at: Date.now(), links: new Map() };
        all.set(file.id, file);
        return { status: 201, body: { id: file.id, put: { ...link(file, host, 'PUT'), headers: { 'content-type': type, 'x-sum': sha256 } } } };
      }
      if (path === '/v1/files') {
        const chat = url.searchParams.get('chat');
        return { status: 200, body: { files: [...all.values()].filter((one) => one.chat === chat && one.ready).reverse().map(facts) } };
      }
      const [, id, done] = /^\/v1\/files\/([^/]+)(\/done)?$/.exec(path) ?? [];
      const file = all.get(id);
      if (!file) return refuse(404, 'no such file');
      if (done) {
        if (!file.bytes) return refuse(409, 'it is not there yet');
        file.ready = true;
        return { status: 200, body: { ...facts(file), state: 'ready' } };
      }
      return { status: 200, body: { ...facts(file), get: link(file, host, 'GET') } };
    },

    /** What may be in a message to `chat`: the files, or why not. A file of no chat yet is then its. */
    bind(ids = [], chat) {
      if (ids.length > max_per_message) return refuse(400, 'too many files');
      const found = ids.map((id) => all.get(id));
      if (found.some((file) => !file)) return refuse(404, 'no such file');
      if (found.some((file) => !file.ready)) return refuse(409, 'a file is not there yet');
      if (found.some((file) => file.chat && file.chat !== chat)) return refuse(403, 'a file of another chat');
      for (const file of found) file.chat = chat;
      return { files: found.map(facts) };
    },

    async store(request, response, url) {
      const file = all.get(url.pathname.slice('/store/'.length));
      const key = file?.links.get(url.searchParams.get('key'));
      const end = (status) => response.writeHead(status).end();
      if (!key || key.verb !== request.method || key.until < Date.now()) {
        request.resume();
        return end(403);
      }
      if (request.method === 'GET') {
        response.writeHead(200, { 'content-type': file.type ?? 'application/octet-stream' });
        return response.end(file.bytes);
      }
      if (files.cut > 0) {
        files.cut -= 1;
        return request.destroy();
      }
      const chunks = [];
      for await (const chunk of request) chunks.push(chunk);
      const bytes = Buffer.concat(chunks);
      files.puts.push(file.id);
      if (createHash('sha256').update(bytes).digest('hex') !== file.sha256 || request.headers['x-sum'] !== file.sha256) return end(400);
      file.bytes = bytes;
      end(200);
    },
  };
  return files;
}
