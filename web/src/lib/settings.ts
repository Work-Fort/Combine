// SPDX-License-Identifier: Apache-2.0
// The settings API's answers (workfort.combine.v1, settings.proto).
import type { JsonValue } from '@bufbuild/protobuf';
import { fromWireJson, ListSettingsResponseSchema, SettingSchema, type ListSettingsResponse, type Setting } from '@workfort/proto';

export type { ListSettingsResponse, Setting };

export const readSettings = (answer: unknown): ListSettingsResponse => fromWireJson(ListSettingsResponseSchema, answer as JsonValue);
export const readSetting = (answer: unknown): Setting => fromWireJson(SettingSchema, answer as JsonValue);
