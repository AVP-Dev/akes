-- Temperature support and useful values vary by provider and model. Earlier
-- releases enabled a global 0.2 default for every new provider connection.
-- Those records could not set the value per model through Settings, so disable
-- only that legacy default and leave explicitly different values untouched.
UPDATE provider_connections
SET use_temperature = 0
WHERE use_temperature = 1 AND temperature = 0.2;
