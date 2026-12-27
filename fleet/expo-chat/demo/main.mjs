import { createFleet } from './server.mjs';

const url = await createFleet().listen(Number(process.argv[2] || 7979));
console.log(`A made-up fleet at ${url}`);
