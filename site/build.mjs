import { cp, mkdir, readFile, rm, stat } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const siteRoot = path.dirname(fileURLToPath(import.meta.url));
const output = path.join(siteRoot, 'dist');
const files = ['index.html', 'styles.css', 'shuttle-symbol.svg', 'Poppins-ExtraBold.ttf', 'OFL-Poppins.txt'];

for (const file of [...files, '404.html']) {
  const source = path.join(siteRoot, file);
  const info = await stat(source).catch(() => null);
  if (!info?.isFile()) throw new Error(`required site file is missing: ${file}`);
}

for (const page of ['index.html', '404.html']) {
	const html = await readFile(path.join(siteRoot, page), 'utf8');
	if (!/^<!doctype html>/i.test(html) || !/<title>[^<]+<\/title>/i.test(html) || !/<main\b/i.test(html)) {
		throw new Error(`${page} needs a doctype, a title, and a main landmark`);
	}
	for (const [, reference] of html.matchAll(/(?:href|src)="([^"]+)"/g)) {
		if (reference.startsWith('#') || /^[a-z][a-z\d+.-]*:/i.test(reference)) continue;
		const localPath = reference.split(/[?#]/, 1)[0];
		const target = path.resolve(siteRoot, localPath || 'index.html');
		if (target !== siteRoot && !target.startsWith(`${siteRoot}${path.sep}`)) throw new Error(`${page} reference escapes site directory: ${reference}`);
		const targetFile = localPath.endsWith('/') ? path.join(target, 'index.html') : target;
		const info = await stat(targetFile).catch(() => null);
		if (!info?.isFile()) throw new Error(`${page} reference does not exist: ${reference}`);
	}
}

await rm(output, { recursive: true, force: true });
await mkdir(output, { recursive: true });
for (const file of files) await cp(path.join(siteRoot, file), path.join(output, file));
await cp(path.join(siteRoot, '404.html'), path.join(output, '404.html'));
console.log(`Built ${files.length + 1} static files in ${path.relative(process.cwd(), output)}`);
