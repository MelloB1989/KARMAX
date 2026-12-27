import type { Ask } from '../chat/types';
import type { FilesOffer } from './types';

export type FleetAbout = { version?: string; files?: FilesOffer };

/** `GET /v1/about`. An older server does not know it, and then has nothing to say. */
export async function aboutFleet(ask: Ask): Promise<FleetAbout> {
  const response = await ask('/v1/about');
  if (response.status === 404) return {};
  if (!response.ok) throw new Error(`HTTP ${response.status}`);
  const about = (await response.json()) as FleetAbout;
  const { files } = about;
  return typeof files?.max_bytes === 'number' && typeof files.max_per_message === 'number' ? about : { version: about.version };
}
