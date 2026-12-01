import { defineConfig } from '@playwright/test'
const base=process.env.RM_E2E_BASE
if(!base||new URL(base).hostname!=='127.0.0.1')throw new Error('Run through the owned Go browser fixture with a literal-loopback RM_E2E_BASE')
export default defineConfig({testDir:'./e2e',workers:1,fullyParallel:false,timeout:90000,retries:0,use:{actionTimeout:10000,baseURL:base,browserName:'chromium',viewport:{width:1440,height:1000},trace:'off',screenshot:'off',video:'off'},reporter:'list'})
